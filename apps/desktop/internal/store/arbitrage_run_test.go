package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func TestArbitrageCheckpointStressAndIndependentBooks(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := decimal.RequireFromString
	const start = 1_760_000_000_000
	rules := []engine.InstrumentRule{
		{Key: "binance:BTCUSDT", Product: "BTCUSDT", Venue: "binance", Underlying: "BTC", Quote: "USDT", Settle: "USDT", Multiplier: d("1"), MarketType: "spot", QuantityUnit: "base", QuantityStep: d("0.1"), PriceTick: d("1"), Version: 1},
		{Key: "okx:BTC-USDT-SWAP", Product: "BTC-USDT-SWAP", Venue: "okx", Underlying: "BTC", Quote: "USDT", Settle: "USDT", Multiplier: d("0.01"), MarketType: "perpetual", QuantityUnit: "contract", QuantityStep: d("1"), PriceTick: d("1"), Version: 1},
	}
	add := func(index int, id string, when int64, p engine.EventPayload) engine.MarketEvent {
		r := rules[index]
		return engine.MarketEvent{ID: id, Instrument: r.Key, Venue: r.Venue, ObservedAt: when, Provenance: "test-fixture", Quality: "ok", Kind: p.Kind, Payload: p}
	}
	book := func(bid, ask, size string) engine.EventPayload {
		return engine.EventPayload{Kind: "book-snapshot", Bids: []engine.BookLevel{{Price: d(bid), Quantity: d(size)}}, Asks: []engine.BookLevel{{Price: d(ask), Quantity: d(size)}}}
	}
	events := []engine.MarketEvent{
		add(0, "spot-book", start, book("99", "100", "2")),
		add(1, "perp-book", start, book("105", "106", "200")),
		add(0, "spot-mark", start+1000, engine.EventPayload{Kind: "mark", Price: d("102")}),
		add(1, "perp-mark", start+1000, engine.EventPayload{Kind: "mark", Price: d("102")}),
	}
	meta, err := db.SaveArbEvidence(ctx, events, rules)
	if err != nil || !meta.Quality.Usable {
		t.Fatalf("save: %v %+v", err, meta)
	}
	draft := engine.ArbDraft{Hypothesis: "Test independent venues and matched units", DatasetID: meta.ID,
		Legs: []engine.ArbLeg{
			{ID: "spot", Account: "spot", Instrument: rules[0].Key, Side: "buy", OrderType: "market", Quantity: d("1")},
			{ID: "perp", Account: "perp", Instrument: rules[1].Key, Side: "sell", OrderType: "market", Quantity: d("100")},
		},
		Capital: []engine.ArbCapital{{Account: "spot", Venue: "binance", Currency: "USDT", Amount: d("1000")},
			{Account: "perp", Venue: "okx", Currency: "USDT", Amount: d("1000")}},
		Execution: engine.ArbExecution{Queue: "trade-through"}, Policy: engine.ArbPolicy{FailurePolicy: "hold-and-flag", MaxExposure: d("1"), MaxNakedMS: 1000},
		Evidence: engine.ArbEvidence{Dataset: "test-fixture", Instruments: "observed", FX: "observed", Depth: "observed", Funding: "missing"}, Terminal: "leave-open",
	}
	spec, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{StopAfter: 2})
	if err != nil || paused.Status != "paused" || paused.EventCursor != "perp-book" || paused.PrefixHash == "" {
		t.Fatalf("pause: %v %+v", err, paused)
	}
	items, err := db.ArbRuns(ctx, 1)
	if err != nil || len(items) != 1 || items[0].RunID != spec.ID || items[0].Status != "paused" || items[0].EventCursor != paused.EventCursor || items[0].OutcomeID != nil {
		t.Fatalf("checkpoint discovery: %+v, %v", items, err)
	}
	if _, err := db.ArbFills(ctx, spec.ID, 0, 1); err == nil || err.Error() != "fills are published with the completed report" {
		t.Fatalf("checkpoint fill visibility: %v", err)
	}
	if _, err := db.ArbFills(ctx, "missing", 0, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing fill run: %v", err)
	}
	restore, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if restore.Report.PnL.Net == nil || !restore.Report.PnL.Net.Equal(d("5")) || !restore.Report.PnL.Reconciled || !restore.Report.Residual["BTC"].IsZero() {
		t.Fatalf("reconciliation: %+v", restore.Report)
	}
	page, err := db.ArbFills(ctx, spec.ID, 0, 1)
	if err != nil || page.Next == nil || page.Items[0].Source != "spot-book" {
		t.Fatalf("fill evidence: %v %+v", err, page)
	}
	page, err = db.ArbFills(ctx, spec.ID, *page.Next, 1)
	if err != nil || page.Next != nil || page.Items[0].Source != "perp-book" {
		t.Fatalf("fill evidence: %v %+v", err, page)
	}
	fraction := d("0.25")
	stress, err := db.RunArbStress(ctx, spec.ID, engine.ArbStress{Label: "Depth quarter", Fraction: &fraction})
	if err != nil || stress.Delta == nil || !stress.Delta.Equal(d("-2.5")) {
		t.Fatalf("stress: %v %+v", err, stress)
	}
	items, err = db.ArbRuns(ctx, 1)
	if err != nil || len(items) != 1 || items[0].RunID != stress.Outcome.SpecID || items[0].Status != stress.Outcome.Status ||
		items[0].OutcomeID == nil || *items[0].OutcomeID != stress.Outcome.OutcomeID {
		t.Fatalf("latest completed run: %+v, %v", items, err)
	}
	baselines, err := db.ArbBaselines(ctx)
	if err != nil || len(baselines) != 1 || baselines[0].ID != spec.ID {
		t.Fatalf("baseline discovery included a stress scenario: %+v, %v", baselines, err)
	}
	comp, err := db.ArbComparison(ctx, stress.Outcome.SpecID, 0, 2)
	if err != nil || comp.Selected == nil || len(comp.Scenarios) != 1 {
		t.Fatalf("comparison: %v %+v", err, comp)
	}
	raw, err := json.Marshal(restore.Report)
	if err != nil || len(raw) == 0 {
		t.Fatal("report is not serializable")
	}
	draft.Execution.Slippage = d("0.01")
	slipped, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	out, err := db.RunArb(ctx, slipped.ID, model.ArbRunOptions{})
	if err != nil || out.Report.PnL.Net == nil || !out.Report.PnL.Net.Equal(d("2.95")) || !out.Report.Costs.Slippage.Equal(d("2.05")) {
		t.Fatalf("slippage must affect both settlement and the cost report: %v %+v", err, out.Report)
	}
	draft.Execution.Slippage = decimal.Zero
	draft.ParentID = &spec.ID
	draft.Terminal = "close-at-last-event"
	closeSpec, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	baselines, err = db.ArbBaselines(ctx)
	if err != nil || len(baselines) != 3 || !slices.ContainsFunc(baselines, func(base engine.ArbSpec) bool { return base.ID == closeSpec.ID }) {
		t.Fatalf("derived baseline missing from discovery: %+v, %v", baselines, err)
	}
	out, err = db.RunArb(ctx, closeSpec.ID, model.ArbRunOptions{})
	if err != nil || out.Report.PnL.Net == nil || !out.Report.PnL.Net.Equal(d("-2")) {
		t.Fatalf("terminal fills must use recorded executable prices: %v %+v", err, out.Report)
	}
	page, err = db.ArbFills(ctx, closeSpec.ID, 2, 2)
	if err != nil || len(page.Items) != 2 || page.Items[0].Source != "spot-book" || page.Items[1].Source != "perp-book" {
		t.Fatalf("terminal fills must reference the book rather than the mark: %v %+v", err, page)
	}
	draft.Terminal = "leave-open"
	draft.Legs[0].Side = "sell"
	withoutInventory, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	out, err = db.RunArb(ctx, withoutInventory.ID, model.ArbRunOptions{})
	if err != nil || out.Report.Legs[0].Status != "rejected" || !out.Report.Legs[0].Filled.IsZero() {
		t.Fatalf("spot sell without inventory: %v %+v", err, out.Report)
	}
	draft.Capital[0].Inventory = []engine.ArbInventory{{Instrument: rules[0].Key, Quantity: d("1"), Basis: d("100")}}
	withInventory, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	out, err = db.RunArb(ctx, withInventory.ID, model.ArbRunOptions{})
	if err != nil || out.Report.PnL.Net == nil || !out.Report.PnL.Net.Equal(d("2")) || !out.Report.PnL.Reconciled {
		t.Fatalf("opening spot inventory must enter the settlement basis: %v %+v", err, out.Report)
	}
	reordered := []engine.MarketEvent{events[1], events[0], events[2], events[3]}
	meta, err = db.SaveArbEvidence(ctx, reordered, nil)
	if err != nil {
		t.Fatal(err)
	}
	draft.DatasetID = meta.ID
	draft.Capital[0].Inventory = nil
	draft.Policy.FailurePolicy = "unwind-unhedged"
	cap := d("110")
	draft.Policy.RemediationLimit = &cap
	unwind, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	out, err = db.RunArb(ctx, unwind.ID, model.ArbRunOptions{})
	if err != nil || !out.Report.Residual["BTC"].IsZero() || out.Report.PnL.Net == nil || !out.Report.PnL.Net.Equal(d("-1")) {
		t.Fatalf("a rejected leg must unwind the filled leg on subsequent evidence: %v %+v", err, out.Report)
	}
}
