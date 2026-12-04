package workstation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/shopspring/decimal"
)

type overlappingPaperFeed struct {
	Feed
	quoteStarted chan struct{}
	quoteReady   chan struct{}
	ruleRequest  func(context.Context) (engine.InstrumentRule, error)
}

func (f overlappingPaperFeed) SpotRule(ctx context.Context, _ engine.Market) (engine.InstrumentRule, error) {
	select {
	case <-f.quoteStarted:
		return f.ruleRequest(ctx)
	case <-ctx.Done():
		return engine.InstrumentRule{}, ctx.Err()
	}
}

func (f overlappingPaperFeed) Quote(ctx context.Context, m engine.Market) (model.Quote, error) {
	close(f.quoteStarted)
	select {
	case <-f.quoteReady:
		return model.Quote{Market: m, Bid: decimal.NewFromInt(99), Ask: decimal.NewFromInt(100), FetchedAt: time.Now()}, nil
	case <-ctx.Done():
		return model.Quote{}, ctx.Err()
	}
}

func TestSpotPreparationOverlapsPublicEvidenceAndRechecksReplay(t *testing.T) {
	for _, withReplay := range []bool{false, true} {
		name := "normal"
		if withReplay {
			name = "replay starts during quote"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
			if _, err := db.OpenSharedSpot(ctx, m.Exchange, "USDT"); err != nil {
				t.Fatal(err)
			}
			feed := overlappingPaperFeed{quoteStarted: make(chan struct{}), quoteReady: make(chan struct{})}
			feed.ruleRequest = func(ctx context.Context) (engine.InstrumentRule, error) {
				defer close(feed.quoteReady)
				if withReplay {
					cutoff := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
					bars := make([]engine.Candle, 3)
					for i := range bars {
						bars[i] = engine.Candle{Timestamp: cutoff.Add(time.Duration(i-2) * time.Minute).UnixMilli(), Open: 100, High: 100, Low: 100, Close: 100}
					}
					if _, err := db.StartReplay(ctx, model.Dataset{Market: m, History: model.History{Bars: bars, Source: "fixture"}}, cutoff); err != nil {
						return engine.InstrumentRule{}, err
					}
				}
				return engine.InstrumentRule{MinimumQuantity: decimal.NewFromInt(1), QuantityStep: decimal.NewFromInt(1)}, nil
			}
			s := Service{DB: db, Feed: feed}
			preview, err := s.PrepareOrder(ctx, m, "buy", decimal.NewFromInt(1), nil)
			if withReplay {
				if !errors.Is(err, model.ErrReplay) || preview.Fill != nil {
					t.Fatalf("prepare during Replay = %+v, %v", preview, err)
				}
				return
			}
			if err != nil || preview.ID == "" || preview.Status != "prepared" || !preview.Protection.Equal(decimal.NewFromInt(100)) {
				t.Fatalf("prepare = %+v, %v", preview, err)
			}
		})
	}
}
