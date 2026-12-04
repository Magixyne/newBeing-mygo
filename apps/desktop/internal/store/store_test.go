package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func TestReplayCursorAndTransactions(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	navigation, err := db.RequestNavigation(ctx, model.Navigation{Workspace: "research"})
	if err != nil {
		t.Fatal(err)
	}
	m := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
	if _, err := db.OpenSharedSpot(ctx, m.Exchange, "USDT"); err != nil {
		t.Fatal(err)
	}
	quote := model.Quote{Market: m, Bid: decimal.NewFromInt(99), Ask: decimal.NewFromInt(100), FetchedAt: time.Now()}
	preview, err := db.CreatePreview(ctx, m, "buy", decimal.NewFromInt(1), nil, quote)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Minute)
	bars := make([]engine.Candle, 5)
	for i := range bars {
		bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * time.Minute).UnixMilli(), Open: 100, High: 110, Low: 90, Close: 102, Volume: 20}
	}
	data := model.Dataset{Market: m, History: model.History{Source: "TEST FIXTURE", Bars: bars}}
	r, err := db.StartReplay(ctx, data, base.Add(2*time.Minute))
	if err != nil || len(r.Bars) != 2 {
		t.Fatalf("unexpected seed: %d, %v", len(r.Bars), err)
	}
	if _, err = db.StartReplay(ctx, data, base.Add(2*time.Minute)); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("second active Replay was not blocked: %v", err)
	}
	if _, err = db.ResearchDataset(ctx, r.DatasetID); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("frozen future data was readable: %v", err)
	}
	if _, err = db.SharedSpot(ctx, m.Exchange, "USDT"); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("normal Paper was readable: %v", err)
	}
	if _, err := db.Preview(ctx, preview.ID); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("Paper review was visible during Replay: %v", err)
	}
	if _, _, err := db.ConfirmPreview(ctx, preview.ID, quote); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("Paper review was confirmable during Replay: %v", err)
	}
	if err := db.DismissPreview(ctx, preview.ID); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("Paper review was dismissible during Replay: %v", err)
	}
	order := engine.ReplayOrder{ID: "buy-1", Side: "buy", Type: "market", Quantity: decimal.NewFromInt(1)}
	r, err = db.ReplayCommand(ctx, r.ID, r.Revision, model.ReplayCommand{Action: "order", Order: order})
	if err != nil || len(r.Fills) != 0 {
		t.Fatalf("order should wait for next bar: %+v, %v", r.Fills, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	active, err := db.ActiveReplay(ctx)
	if err != nil || active == nil || active.Revision != r.Revision || len(active.Bars) != 2 {
		t.Fatalf("Replay did not recover after reopen: %+v, %v", active, err)
	}
	activity, err := db.Activity(ctx)
	if err != nil || activity.ReplayID != active.ID || activity.ReplayRevision != active.Revision || activity.Navigation.ID != "" {
		t.Fatalf("unexpected active workspace marker: %+v, %v", activity, err)
	}
	if _, err = db.ReplayCommand(ctx, active.ID, active.Revision-1, model.ReplayCommand{Action: "step"}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale Replay revision accepted: %v", err)
	}
	r, err = db.ReplayCommand(ctx, active.ID, active.Revision, model.ReplayCommand{Action: "step"})
	if err != nil || len(r.Bars) != 3 || r.Cursor != bars[2].Timestamp || len(r.Fills) != 1 ||
		r.Fills[0].Time != bars[2].Timestamp || !r.Fills[0].Price.Equal(decimal.RequireFromString("100.05")) {
		t.Fatalf("unexpected advance or next-open fill: %+v, %v", r, err)
	}
	r, err = db.ReplayCommand(ctx, r.ID, r.Revision, model.ReplayCommand{Action: "finish", SaveJournal: true, Notes: "Finished review", Tags: []string{" review "}})
	if err != nil || !r.Finished || r.Notes != "Finished review" || len(r.Tags) != 1 || r.Tags[0] != "review" {
		t.Fatalf("finish failed: %v", err)
	}
	if err = db.LiveAllowed(ctx); err != nil {
		t.Fatal(err)
	}
	activity, err = db.Activity(ctx)
	if err != nil || activity.ReplayID != "" || activity.Navigation.ID != navigation.ID {
		t.Fatalf("unexpected workspace marker after finishing Replay: %+v, %v", activity, err)
	}
	if persisted, err := db.Preview(ctx, preview.ID); err != nil || persisted.Status != "prepared" || persisted.Fill != nil {
		t.Fatalf("active Replay mutated the Paper review: %+v, %v", persisted, err)
	}
}

func TestReplayFrozenPrefixAcrossDuplicateCommands(t *testing.T) {
	for _, tc := range []struct {
		name, timeframe string
		seed, count     int
		cutoffOffset    time.Duration
	}{
		{"minimum-seed", "1m", 2, 4, 0},
		{"exclusive-next-close", "5m", 3, 7, 5*time.Minute - time.Millisecond},
		{"single-hidden-bar", "15m", 4, 5, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			db, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			interval := model.Interval(tc.timeframe)
			market := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: tc.timeframe}
			bars := make([]engine.Candle, tc.count)
			for i := range bars {
				price := float64(100 + 7*i)
				bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * interval).UnixMilli(), Open: price, Close: price + 1, Low: price - 2, High: price + 3, Volume: float64(i + 1)}
			}
			data := model.Dataset{Market: market, History: model.History{Bars: bars, Source: "frozen fixture"}}
			result, err := db.SaveResult(ctx, data, engine.Result{Market: market})
			if err != nil {
				t.Fatal(err)
			}
			changed := data
			changed.History.Bars = slices.Clone(bars)
			changed.History.Bars[tc.seed].Close++
			writeFixture := func(fixture model.Dataset) {
				t.Helper()
				payload, err := json.Marshal(fixture)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.db.ExecContext(ctx, "UPDATE desktop_datasets SET payload=? WHERE id=?", payload, result.DatasetID); err != nil {
					t.Fatal(err)
				}
			}
			cutoff := base.Add(time.Duration(tc.seed)*interval + tc.cutoffOffset)
			writeFixture(changed)
			if _, err := db.StartReplay(ctx, data, cutoff); err == nil {
				t.Fatal("Replay started against an already corrupted snapshot")
			}
			if active, err := db.ActiveReplay(ctx); err != nil || active != nil {
				t.Fatalf("failed start published Replay: %+v, %v", active, err)
			}
			if _, err := db.ResearchDataset(ctx, result.DatasetID); err == nil || err.Error() != "frozen candle dataset failed digest verification" {
				t.Fatalf("failed start rewrote the corrupted snapshot: %v", err)
			}
			writeFixture(data)
			replay, err := db.StartReplay(ctx, data, cutoff)
			if err != nil || replay.DatasetID != result.DatasetID || replay.Source != data.History.Source {
				t.Fatalf("start did not bind the saved dataset: %+v, %v", replay, err)
			}
			assertPrefix := func(r engine.Replay, count int) {
				t.Helper()
				if !slices.Equal(r.Bars, bars[:count]) || r.Cursor != bars[count-1].Timestamp {
					t.Fatalf("cursor %d and bars %v do not match frozen prefix of length %d", r.Cursor, r.Bars, count)
				}
			}
			assertPrefix(replay, tc.seed)
			if _, err := db.ResearchDataset(ctx, replay.DatasetID); !errors.Is(err, model.ErrReplay) {
				t.Fatalf("frozen dataset visible during Replay: %v", err)
			}
			if _, err := db.Result(ctx, result.ResultID); !errors.Is(err, model.ErrReplay) {
				t.Fatalf("saved research visible during Replay: %v", err)
			}
			order := model.ReplayCommand{Action: "order", Order: engine.ReplayOrder{ID: "one-order", Side: "buy", Type: "market", Quantity: decimal.NewFromInt(1)}}
			submitted, err := db.ReplayCommand(ctx, replay.ID, replay.Revision, order)
			if err != nil || submitted.Revision != replay.Revision+1 {
				t.Fatalf("submit: %+v, %v", submitted, err)
			}
			if _, err := db.ReplayCommand(ctx, replay.ID, replay.Revision, order); !errors.Is(err, model.ErrConflict) {
				t.Fatalf("stale submit retry: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			active := func() engine.Replay {
				t.Helper()
				r, err := db.ActiveReplay(ctx)
				if err != nil || r == nil {
					t.Fatalf("reload Replay: %+v, %v", r, err)
				}
				return *r
			}
			before := active()
			assertPrefix(before, tc.seed)
			if before.ID != replay.ID || before.Revision != submitted.Revision || len(before.Orders) != 1 || len(before.Fills) != 0 {
				t.Fatalf("pending order did not survive reopen: %+v", before)
			}
			order.Order.Quantity = decimal.NewFromInt(2)
			if _, err := db.ReplayCommand(ctx, before.ID, before.Revision, order); err == nil {
				t.Fatal("duplicate order ID with changed quantity was accepted")
			}
			step := model.ReplayCommand{Action: "step"}
			writeFixture(changed)
			if _, err := db.ReplayCommand(ctx, before.ID, before.Revision, step); err == nil || err.Error() != "frozen candle dataset failed digest verification" {
				t.Fatalf("modified hidden candle: %v", err)
			}
			if after := active(); !reflect.DeepEqual(after, before) {
				t.Fatalf("failed commands changed persisted Replay: %+v", after)
			}
			writeFixture(data)
			start, stepped := make(chan struct{}), make(chan error, 2)
			for range 2 {
				go func() {
					<-start
					_, err := db.ReplayCommand(ctx, before.ID, before.Revision, step)
					stepped <- err
				}()
			}
			close(start)
			first, second := <-stepped, <-stepped
			if !((first == nil && errors.Is(second, model.ErrConflict)) || (second == nil && errors.Is(first, model.ErrConflict))) {
				t.Fatalf("concurrent steps at one revision: %v, %v", first, second)
			}
			current := active()
			for count := tc.seed + 1; count <= tc.count; count++ {
				assertPrefix(current, count)
				if current.Revision != before.Revision+count-tc.seed || len(current.Fills) != 1 || current.Fills[0].OrderID != order.Order.ID || current.Fills[0].Time != bars[tc.seed].Timestamp || !current.Fills[0].Quantity.Equal(decimal.NewFromInt(1)) {
					t.Fatalf("incorrect revision or settlement after step: %+v", current)
				}
				next, err := db.ReplayCommand(ctx, current.ID, current.Revision, step)
				if count == tc.count {
					if !errors.Is(err, model.ErrNoNext) || !reflect.DeepEqual(active(), current) {
						t.Fatalf("snapshot exhaustion changed persisted state: %v", err)
					}
					break
				}
				if err != nil || next.Revision != current.Revision+1 {
					t.Fatalf("advance: %+v, %v", next, err)
				}
				current = active()
			}
			if _, err := db.ReplayCommand(ctx, current.ID, current.Revision, model.ReplayCommand{Action: "finish"}); err != nil {
				t.Fatal(err)
			}
			if restored, err := db.ResearchDataset(ctx, replay.DatasetID); err != nil || !slices.Equal(restored.History.Bars, bars) {
				t.Fatalf("frozen research did not reappear after finish: %+v, %v", restored, err)
			}
		})
	}
}

func TestEvaluationHistoryKeepsHoldoutSegmentsOutOfBacktestList(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
	bars := make([]engine.Candle, 80)
	for i := range bars {
		price := 100 + float64(i)
		bars[i] = engine.Candle{Timestamp: 1_750_000_000_000 + int64(i)*60_000, Open: price, High: price + 1, Low: price - 1, Close: price, Volume: 10}
	}
	data := model.Dataset{Market: m, History: model.History{Bars: bars, Source: "TEST FIXTURE"}}
	c := engine.DefaultConfig()
	run, err := engine.Backtest(m, bars, "sma-crossover", nil, c)
	if err != nil {
		t.Fatal(err)
	}
	run, err = db.SaveResult(ctx, data, run)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := engine.EvaluateHoldout(ctx, m, bars, 60_000, engine.HoldoutInput{
		DatasetID: run.DatasetID, StrategyID: run.StrategyID, Candidates: []engine.Parameters{{}}, Config: c, Split: 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	eval, err = db.SaveEvaluation(ctx, data, eval)
	if err != nil || eval.Holdout.Segment != "holdout" || eval.Training[0].Segment != "training" {
		t.Fatalf("evaluation segment identity: %v", err)
	}
	results, err := db.Results(ctx)
	if err != nil || len(results) != 1 || results[0].ResultID != run.ResultID {
		t.Fatalf("primary result list: %d results, %v", len(results), err)
	}
	history, err := db.EvaluationHistory(ctx, run.DatasetID, run.StrategyID)
	if err != nil || len(history) != 1 || history[0].Mode != "fixed holdout" || history[0].Train == nil || history[0].Test == nil {
		t.Fatalf("evaluation history: %+v, %v", history, err)
	}
}
