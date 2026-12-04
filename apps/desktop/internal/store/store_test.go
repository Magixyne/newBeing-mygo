package store

import (
	"errors"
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
