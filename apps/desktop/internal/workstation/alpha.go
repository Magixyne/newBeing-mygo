package workstation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

const alphaJSONLimit = 128 << 20

func (s Service) ImportAlphaDataset(ctx context.Context, source io.Reader) (model.AlphaDatasetSummary, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	defer s.Research.release()
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	limited := &io.LimitedReader{R: researchReader{ctx, source}, N: alphaJSONLimit + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	var data engine.AlphaDataset
	if err := dec.Decode(&data); err != nil {
		if limited.N == 0 {
			return model.AlphaDatasetSummary{}, errors.New("AlphaLab JSON exceeds 128 MiB")
		}
		return model.AlphaDatasetSummary{}, fmt.Errorf("read AlphaLab panel: %w", err)
	}
	err := dec.Decode(new(json.RawMessage))
	if ctx.Err() != nil {
		return model.AlphaDatasetSummary{}, ctx.Err()
	}
	if limited.N == 0 {
		return model.AlphaDatasetSummary{}, errors.New("AlphaLab JSON exceeds 128 MiB")
	}
	if err != io.EOF {
		return model.AlphaDatasetSummary{}, errors.New("expected a single AlphaLab JSON panel")
	}
	return s.DB.SaveAlphaDataset(ctx, data)
}

// SaveAlphaDataset publishes a panel already decoded by a typed client.
func (s Service) SaveAlphaDataset(ctx context.Context, data engine.AlphaDataset) (model.AlphaDatasetSummary, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	defer s.Research.release()
	return s.DB.SaveAlphaDataset(ctx, data)
}

func (s Service) CaptureAlphaDaily(ctx context.Context, in model.AlphaCapture) (model.AlphaDatasetSummary, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	defer s.Research.release()
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	if len(in.Symbols) < 2 || len(in.Symbols) > 20 || in.Count < 2 || in.Count > model.MaxLatestBars {
		return model.AlphaDatasetSummary{}, fmt.Errorf("choose 2–20 same-currency pairs and 2–%d completed daily candles", model.MaxLatestBars)
	}
	markets := make([]engine.Market, 0, len(in.Symbols))
	seen := make(map[string]bool, len(in.Symbols))
	var currency string
	for _, symbol := range in.Symbols {
		m := engine.Market{Exchange: in.Exchange, Symbol: strings.ToUpper(strings.TrimSpace(symbol)), Timeframe: "1d"}
		if err := model.ValidateMarket(m); err != nil {
			return model.AlphaDatasetSummary{}, fmt.Errorf("%q: %w", symbol, err)
		}
		_, quote, _ := strings.Cut(m.Symbol, "/")
		if seen[m.Symbol] || currency != "" && quote != currency {
			return model.AlphaDatasetSummary{}, errors.New("choose distinct pairs with the same quote currency")
		}
		seen[m.Symbol], currency = true, quote
		markets = append(markets, m)
	}
	slices.SortFunc(markets, func(a, b engine.Market) int { return strings.Compare(a.Symbol, b.Symbol) })
	step := model.Interval("1d")
	end := time.Now().UTC().Truncate(step)
	start := end.Add(-time.Duration(in.Count) * step)
	dataset := engine.AlphaDataset{
		Name: fmt.Sprintf("%s %s daily candles (%d pairs)", in.Exchange, currency, len(markets)), Currency: currency,
		Sessions: make([]engine.AlphaSession, in.Count),
	}
	for i := range dataset.Sessions {
		open := start.Add(time.Duration(i) * step)
		dataset.Sessions[i] = engine.AlphaSession{
			Date: open.Format(time.DateOnly), OpenAt: open, CloseAt: open.Add(step), Assets: make(map[string]engine.AlphaObservation, len(markets)),
		}
	}
	for _, m := range markets {
		data, err := s.ResearchHistory(ctx, m, model.CandleWindow{Start: start, End: end})
		if err != nil {
			return model.AlphaDatasetSummary{}, fmt.Errorf("%s: %w", m.Symbol, err)
		}
		received := time.Now().UTC()
		bars := data.History.Bars
		if len(bars) != len(dataset.Sessions) || strings.TrimSpace(data.History.Source) == "" {
			return model.AlphaDatasetSummary{}, fmt.Errorf("%s: incomplete candles or source evidence", m.Symbol)
		}
		if err := engine.ValidateHistory(bars, step.Milliseconds()); err != nil {
			return model.AlphaDatasetSummary{}, fmt.Errorf("%s: %w", m.Symbol, err)
		}
		if dataset.Source == "" {
			dataset.Source = data.History.Source
		}
		for i, bar := range bars {
			session := &dataset.Sessions[i]
			if bar.Timestamp != session.OpenAt.UnixMilli() {
				return model.AlphaDatasetSummary{}, fmt.Errorf("%s: expected a completed candle at %s UTC", m.Symbol, session.Date)
			}
			values := map[string]*float64{
				"close": &bar.Close, "high": &bar.High, "low": &bar.Low, "volume": &bar.Volume,
			}
			if i > 0 {
				value := bar.Close/bars[i-1].Close - 1
				values["returns"] = &value
			}
			session.Assets[m.Symbol] = engine.AlphaObservation{
				Open: &bar.Open, AvailableAt: session.CloseAt, ReceivedAt: received, Source: data.History.Source, Values: values,
			}
		}
		dataset.ReceivedAt = received
	}
	return s.DB.SaveAlphaDataset(ctx, dataset)
}

func (s Service) RunAlpha(ctx context.Context, in engine.AlphaInput) (model.AlphaReview, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.AlphaReview{}, err
	}
	defer s.Research.release()
	data, err := s.DB.AlphaDataset(ctx, in.DatasetID)
	if err != nil {
		return model.AlphaReview{}, err
	}
	run, err := engine.SimulateAlpha(ctx, data, in)
	if err != nil {
		return model.AlphaReview{}, err
	}
	review, err := alphaReview(ctx, data, run)
	if err != nil {
		return model.AlphaReview{}, err
	}
	return s.DB.SaveAlphaReview(ctx, review)
}

func (s Service) ReviewAlpha(ctx context.Context, id string) (model.AlphaReview, error) {
	review, found, err := s.DB.AlphaReview(ctx, id)
	if err != nil || found {
		return review, err
	}
	if err := s.Research.acquire(ctx); err != nil {
		return model.AlphaReview{}, err
	}
	defer s.Research.release()
	data, err := s.DB.AlphaDataset(ctx, review.Run.Input.DatasetID)
	if err != nil {
		return model.AlphaReview{}, err
	}
	review, err = alphaReview(ctx, data, review.Run)
	if err != nil {
		return model.AlphaReview{}, err
	}
	return s.DB.SaveAlphaReview(ctx, review)
}

func alphaReview(ctx context.Context, data engine.AlphaDataset, run engine.AlphaRun) (model.AlphaReview, error) {
	out := model.AlphaReview{Run: run}
	var subs map[string]engine.AlphaRun
	if run.Input.Settings.Universe == "TOP3000" {
		subs = make(map[string]engine.AlphaRun, 2)
		out.SubUniverses, out.MissingSamples = make(map[string]engine.AlphaMetrics, 2), make(map[string]string, 2)
		for _, universe := range []string{"TOP1000", "TOP500"} {
			in := run.Input
			in.Settings.Universe = universe
			sub, err := engine.SimulateAlpha(ctx, data, in)
			if ctx.Err() != nil {
				return model.AlphaReview{}, ctx.Err()
			}
			if err != nil {
				out.MissingSamples[universe] = err.Error()
				continue
			}
			subs[universe], out.SubUniverses[universe] = sub, sub.Metrics
		}
	}
	out.Screen = engine.ScreenAlpha(run, subs)
	return out, ctx.Err()
}

func (s Service) AdmitAlpha(ctx context.Context, id, hypothesis string) (model.AlphaPoolEntry, error) {
	review, err := s.ReviewAlpha(ctx, id)
	if err != nil {
		return model.AlphaPoolEntry{}, err
	}
	return s.DB.AdmitAlpha(ctx, id, hypothesis, review.Screen)
}
