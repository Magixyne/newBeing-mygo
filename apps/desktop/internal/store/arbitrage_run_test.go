package store

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
	"modernc.org/sqlite"
)

func TestArbitrageCheckpointStressAndIndependentBooks(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := decimal.RequireFromString
	draft, events := arbPersistenceFixture(t, db)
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
	draft.Capital[0].Inventory = []engine.ArbInventory{{Instrument: draft.Legs[0].Instrument, Quantity: d("1"), Basis: d("100")}}
	withInventory, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	out, err = db.RunArb(ctx, withInventory.ID, model.ArbRunOptions{})
	if err != nil || out.Report.PnL.Net == nil || !out.Report.PnL.Net.Equal(d("2")) || !out.Report.PnL.Reconciled {
		t.Fatalf("opening spot inventory must enter the settlement basis: %v %+v", err, out.Report)
	}
	reordered := []engine.MarketEvent{events[1], events[0], events[2], events[3]}
	meta, err := db.SaveArbEvidence(ctx, reordered, nil)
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

func arbPersistenceFixture(t *testing.T, db *Store) (engine.ArbDraft, []engine.MarketEvent) {
	t.Helper()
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
	meta, err := db.SaveArbEvidence(t.Context(), events, rules)
	if err != nil || !meta.Quality.Usable {
		t.Fatalf("save: %v %+v", err, meta)
	}
	return engine.ArbDraft{Hypothesis: "Test independent venues and matched units", DatasetID: meta.ID,
		Legs: []engine.ArbLeg{
			{ID: "spot", Account: "spot", Instrument: rules[0].Key, Side: "buy", OrderType: "market", Quantity: d("1")},
			{ID: "perp", Account: "perp", Instrument: rules[1].Key, Side: "sell", OrderType: "market", Quantity: d("100")},
		},
		Capital: []engine.ArbCapital{{Account: "spot", Venue: "binance", Currency: "USDT", Amount: d("1000")},
			{Account: "perp", Venue: "okx", Currency: "USDT", Amount: d("1000")}},
		Execution: engine.ArbExecution{Queue: "trade-through"}, Policy: engine.ArbPolicy{FailurePolicy: "hold-and-flag", MaxExposure: d("1"), MaxNakedMS: 1000},
		Evidence: engine.ArbEvidence{Dataset: "test-fixture", Instruments: "observed", FX: "observed", Depth: "observed", Funding: "missing"}, Terminal: "leave-open",
	}, events
}

func TestArbCatalogPreservesFrozenIdentityAndChronology(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	draft, _ := arbPersistenceFixture(t, db)
	freeze := func(d engine.ArbDraft) engine.ArbSpec {
		t.Helper()
		spec, err := db.FreezeArb(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return spec
	}
	baseline := freeze(draft)
	derivedDraft := draft
	derivedDraft.ParentID = &baseline.ID
	derivedDraft.Hypothesis = "Try a separately derived baseline"
	derived := freeze(derivedDraft)
	derivedDraft.Hypothesis = "Try another separately derived baseline"
	tied := freeze(derivedDraft)
	if derived.ID == baseline.ID || tied.ID == baseline.ID || tied.ID == derived.ID {
		t.Fatal("changed hypothesis or lineage reused a frozen spec ID")
	}
	// Set exact writer-format timestamps to avoid dependence on clock resolution.
	baseline.CreatedAt = "2025-10-09T12:00:00.1Z"
	derived.CreatedAt = "2025-10-09T12:00:00.11Z"
	tied.CreatedAt = derived.CreatedAt
	writeSpec := func(spec engine.ArbSpec) {
		t.Helper()
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.ExecContext(ctx, "UPDATE desktop_arb_specs SET created_at=?,payload=? WHERE id=?", spec.CreatedAt, raw, spec.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, spec := range []engine.ArbSpec{baseline, derived, tied} {
		writeSpec(spec)
	}
	wantIDs := []string{min(derived.ID, tied.ID), max(derived.ID, tied.ID), baseline.ID}
	catalogs := []struct {
		name string
		read func() ([]engine.ArbSpec, error)
	}{
		{"baselines", func() ([]engine.ArbSpec, error) { return db.ArbBaselines(ctx) }},
		{"experiments", func() ([]engine.ArbSpec, error) { return db.ArbSpecs(ctx) }},
	}
	for _, catalog := range catalogs {
		t.Run(catalog.name+"/chronology", func(t *testing.T) {
			items, err := catalog.read()
			ids := make([]string, 0, len(items))
			for _, item := range items {
				ids = append(ids, item.ID)
			}
			if err != nil || !slices.Equal(ids, wantIDs) {
				t.Fatalf("catalog order %v, want %v, error %v", ids, wantIDs, err)
			}
		})
	}
	corrupted := baseline
	corrupted.Hypothesis = "Altered frozen hypothesis"
	writeSpec(corrupted)
	_, detailErr := db.ArbSpec(ctx, baseline.ID)
	if detailErr == nil || detailErr.Error() != "frozen experiment fails its digest validation" {
		t.Fatalf("altered spec passed detail lookup: %v", detailErr)
	}
	for _, catalog := range catalogs {
		t.Run(catalog.name+"/digest", func(t *testing.T) {
			if items, err := catalog.read(); len(items) != 0 || err == nil || err.Error() != detailErr.Error() {
				t.Fatalf("catalog returned %d results for a corrupt spec: %v", len(items), err)
			}
		})
	}
	writeSpec(baseline)
	t.Run("repeat-freeze", func(t *testing.T) {
		first, second := draft.Legs[0].Instrument, draft.Legs[1].Instrument
		wantKeys := []string{second, first, second}
		reordered := draft
		reordered.InstrumentKeys = slices.Clone(wantKeys)
		for range 2 {
			retry, err := db.FreezeArb(t.Context(), reordered)
			if err != nil || retry.ID != baseline.ID || retry.CreatedAt != baseline.CreatedAt || !slices.Equal(retry.InstrumentKeys, []string{first, second}) {
				t.Fatalf("freeze retry changed ID, creation time or keys: %s, %s, %q, error %v", retry.ID, retry.CreatedAt, retry.InstrumentKeys, err)
			}
			if !slices.Equal(reordered.InstrumentKeys, wantKeys) {
				t.Errorf("freeze mutated the caller's instrument keys: %q", reordered.InstrumentKeys)
			}
		}
	})
}

func TestArbRunPublishesSummaryAndFillsAtomically(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	draft, _ := arbPersistenceFixture(t, db)
	spec, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{StopAfter: 2})
	if err != nil || paused.Status != "paused" {
		t.Fatalf("pause: %+v, %v", paused, err)
	}
	for _, sequence := range []int{0, 1} {
		// Sequence 1 fails after sequence 0 has already been inserted in the transaction.
		trigger := fmt.Sprintf(`CREATE TRIGGER fail_arb_fill BEFORE INSERT ON desktop_arb_fills WHEN NEW.sequence=%d
			BEGIN SELECT RAISE(ABORT, 'fixture fill publication failure'); END`, sequence)
		if _, err := db.db.ExecContext(ctx, trigger); err != nil {
			t.Fatal(err)
		}
		if _, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{Resume: true}); err == nil || !strings.Contains(err.Error(), "fixture fill publication failure") {
			t.Fatalf("injected publication failure for fill %d: %v", sequence, err)
		}
		if _, err := db.db.ExecContext(ctx, "DROP TRIGGER fail_arb_fill"); err != nil {
			t.Fatal(err)
		}
		if persisted, err := db.ArbRun(ctx, spec.ID); err != nil || persisted != paused {
			t.Fatalf("failed publication changed its checkpoint: %+v, %v", persisted, err)
		}
		if items, err := db.ArbRuns(ctx, 1); err != nil || len(items) != 1 || items[0].RunID != spec.ID || items[0].Status != paused.Status || items[0].EventCursor != paused.EventCursor || items[0].OutcomeID != nil {
			t.Fatalf("failed publication exposed a terminal summary: %+v, %v", items, err)
		}
		var count int
		if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM desktop_arb_fills WHERE spec_id=?", spec.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("partial fills persisted after rollback: %d, %v", count, err)
		}
		if page, err := db.ArbFills(ctx, spec.ID, 0, 1); err == nil || len(page.Items) != 0 {
			t.Fatalf("checkpoint published a fill page: %+v, %v", page, err)
		}
	}
	completed, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{Resume: true})
	if err != nil || completed.Report == nil || completed.Revision != paused.Revision+1 {
		t.Fatalf("complete after rollback: %+v, %v", completed, err)
	}
	if items, err := db.ArbRuns(ctx, 1); err != nil || len(items) != 1 || items[0].RunID != spec.ID || items[0].Status != completed.Status || items[0].EventCursor != completed.EventCursor || items[0].OutcomeID == nil || *items[0].OutcomeID != completed.Report.OutcomeID {
		t.Fatalf("summary disagrees with the committed report: %+v, %v", items, err)
	}
	if retry, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{Resume: true}); err != nil || retry.Report == nil || retry.Report.OutcomeID != completed.Report.OutcomeID || retry.Revision != completed.Revision {
		t.Fatalf("retry changed a completed run: %+v, %v", retry, err)
	}
	for _, limit := range []int{1, 2, 3} {
		var sources []string
		for offset := 0; ; {
			page, err := db.ArbFills(ctx, spec.ID, offset, limit)
			if err != nil || len(page.Items) > limit {
				t.Fatalf("fill page at %d with limit %d: %+v, %v", offset, limit, page, err)
			}
			for _, item := range page.Items {
				sources = append(sources, item.Source)
			}
			if page.Next == nil {
				break
			}
			if *page.Next != offset+limit || *page.Next >= 2 {
				t.Fatalf("invalid page cursor after %d with limit %d: %d", offset, limit, *page.Next)
			}
			offset = *page.Next
		}
		if !slices.Equal(sources, []string{"spot-book", "perp-book"}) {
			t.Fatalf("limit %d did not paginate every committed fill exactly once: %v", limit, sources)
		}
	}
}

func TestArbReadsMaskResultWhenReplayStarts(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	draft, _ := arbPersistenceFixture(t, db)
	spec, err := db.FreezeArb(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RunArb(ctx, spec.ID, model.ArbRunOptions{StopAfter: 2}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2024, 1, 8, 10, 0, 0, 0, time.UTC)
	bars := make([]engine.Candle, 4)
	for i := range bars {
		bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * time.Minute).UnixMilli(), Open: 100, High: 110, Low: 90, Close: 102, Volume: 20}
	}
	data := model.Dataset{
		Market:  engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"},
		History: model.History{Source: "fixture", Bars: bars},
	}
	var replay engine.Replay
	startReplay := func() error {
		var err error
		replay, err = db.StartReplay(ctx, data, base.Add(2*time.Minute))
		return err
	}
	// The function runs inside the evidence SELECT's WAL snapshot. The Replay
	// write uses another connection and commits before the SELECT returns its row.
	function := "start_replay_" + newID()
	if err := sqlite.RegisterScalarFunction(function, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return args[0], startReplay()
	}); err != nil {
		t.Fatal(err)
	}
	// Driver registrations persist for the process, so release the fixture closure.
	defer func() { startReplay = nil }()
	// Newly opened connections receive the registered function.
	db.db.SetMaxIdleConns(0)
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE desktop_arb_datasets RENAME TO dataset_fixture;
		CREATE VIEW desktop_arb_datasets AS SELECT id, metadata, `+function+`(events) AS events FROM dataset_fixture`); err != nil {
		t.Fatal(err)
	}
	t.Run("dataset", func(t *testing.T) {
		meta, events, err := db.ArbDataset(t.Context(), draft.DatasetID)
		if !errors.Is(err, model.ErrReplay) || meta.ID != "" || events != nil {
			t.Fatalf("Replay did not mask evidence: dataset %q, events %d, error %v", meta.ID, len(events), err)
		}
	})
	if _, err := db.ReplayCommand(ctx, replay.ID, replay.Revision, model.ReplayCommand{Action: "finish"}); err != nil {
		t.Fatal(err)
	}
	t.Run("resume", func(t *testing.T) {
		run, err := db.RunArb(t.Context(), spec.ID, model.ArbRunOptions{Resume: true})
		if !errors.Is(err, model.ErrReplay) || run != (model.ArbRun{}) {
			t.Fatalf("Replay did not mask the prior checkpoint: %+v, %v", run, err)
		}
	})
}
