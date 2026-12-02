package workstation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
)

type CaptureInput struct {
	MaxBytes   int            `json:"maxBytes,omitempty"`
	Spot       *engine.Market `json:"spot,omitempty"`
	Derivative string         `json:"derivativeInstrumentId,omitempty"`
	DurationMS int64          `json:"maxDurationMs,omitempty"`
	MaxEvents  int            `json:"maxEvents,omitempty"`
	IntervalMS int64          `json:"intervalMs,omitempty"`
}

type CaptureResult struct {
	Dataset  store.ArbDataset `json:"dataset"`
	Stop     string           `json:"stopReason"`
	Warnings []string         `json:"warnings"`
}

type evidenceFeed interface {
	SpotRule(context.Context, engine.Market) (engine.InstrumentRule, error)
	SpotDepth(context.Context, engine.Market) (engine.EventPayload, error)
	DerivativeRule(context.Context, string) (engine.Instrument, engine.InstrumentRule, error)
	DerivativeEvidence(context.Context, engine.Instrument) ([]market.EventObservation, error)
}

func (s Service) Capture(ctx context.Context, in CaptureInput) (CaptureResult, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return CaptureResult{}, err
	}
	f, ok := s.Feed.(evidenceFeed)
	if !ok {
		return CaptureResult{}, errors.New("public event feed unavailable")
	}
	if in.DurationMS == 0 {
		in.DurationMS = 8_000
	}
	if in.MaxEvents == 0 {
		in.MaxEvents = 80
	}
	if in.IntervalMS == 0 {
		in.IntervalMS = 1_000
	}
	if in.MaxBytes == 0 {
		in.MaxBytes = 4_000_000
	}
	if in.MaxBytes < 1000 || in.MaxBytes > 32_000_000 || in.DurationMS < 1000 || in.DurationMS > 120_000 || in.MaxEvents < 1 || in.MaxEvents > 2000 || in.IntervalMS < 500 || in.IntervalMS > 10_000 ||
		in.Spot == nil && in.Derivative == "" {
		return CaptureResult{}, errors.New("invalid capture targets or recording budget")
	}
	bounded, cancel := context.WithTimeout(ctx, time.Duration(in.DurationMS)*time.Millisecond)
	defer cancel()
	type target struct {
		rule engine.InstrumentRule
		read func(context.Context) ([]market.EventObservation, error)
	}
	targets := []target{}
	result := CaptureResult{Stop: "duration", Warnings: []string{}}
	if in.Spot != nil {
		m := *in.Spot
		r, err := f.SpotRule(bounded, m)
		if err != nil {
			return result, err
		}
		targets = append(targets, target{r, func(ctx context.Context) ([]market.EventObservation, error) {
			book, err := f.SpotDepth(ctx, m)
			return []market.EventObservation{{Payload: book, Observed: time.Now().UnixMilli()}}, err
		}})
	}
	if in.Derivative != "" {
		i, r, err := f.DerivativeRule(bounded, in.Derivative)
		if err != nil {
			return result, err
		}
		targets = append(targets, target{r, func(ctx context.Context) ([]market.EventObservation, error) { return f.DerivativeEvidence(ctx, i) }})
	}
	events := make([]engine.MarketEvent, 0, min(in.MaxEvents, 200))
	session := rand.Text()
	writtenBytes := 2
	ticker := time.NewTicker(time.Duration(in.IntervalMS) * time.Millisecond)
	defer ticker.Stop()
collect:
	for {
		for _, t := range targets {
			if err := s.DB.LiveAllowed(bounded); err != nil {
				if errors.Is(err, store.ErrReplay) {
					return CaptureResult{}, err
				}
				if bounded.Err() != nil {
					break collect
				}
				return result, err
			}
			observations, err := t.read(bounded)
			if err != nil {
				if bounded.Err() != nil {
					break collect
				}
				result.Stop = "feed-error"
				result.Warnings = append(result.Warnings, t.rule.Key+": "+err.Error())
				break collect
			}
			for _, observation := range observations {
				p, observed := observation.Payload, observation.Observed
				n := len(events)
				if n >= in.MaxEvents {
					result.Stop = "event-budget"
					break collect
				}
				if n > 0 {
					observed = max(observed, events[n-1].ObservedAt)
				}
				event := engine.MarketEvent{ID: fmt.Sprintf("%s:%d", session, n), Kind: p.Kind, Payload: p,
					Instrument: t.rule.Key, Venue: t.rule.Venue, ObservedAt: observed, ExchangeTime: observation.Exchange,
					Collector: "newbeing-go-capture/1", Provenance: "public-live", Quality: "ok"}
				if observation.Exchange != nil {
					precision := int64(1)
					event.TimePrecision = &precision
				}
				raw, err := json.Marshal(event)
				if err != nil {
					return result, err
				}
				if writtenBytes+len(raw)+1 > in.MaxBytes {
					result.Stop = "byte-budget"
					break collect
				}
				writtenBytes += len(raw) + 1
				events = append(events, event)
			}
			if len(events) >= in.MaxEvents {
				result.Stop = "event-budget"
				break collect
			}
		}
		select {
		case <-bounded.Done():
			break collect
		case <-ticker.C:
		}
	}
	if len(events) == 0 {
		return result, errors.New("public capture produced no recorded events: " + result.Stop + " " + strings.Join(result.Warnings, " · "))
	}
	if ctx.Err() != nil {
		result.Stop = "cancelled"
	}
	rules := make([]engine.InstrumentRule, 0, len(targets))
	for _, t := range targets {
		rules = append(rules, t.rule)
	}
	// Preserve data already received on user cancellation, but still respect
	// the Replay gate inside the publication transaction.
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	meta, err := s.DB.SaveArbEvidence(save, events, rules)
	result.Dataset = meta
	return result, err
}
