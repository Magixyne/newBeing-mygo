package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func TestSpotReceiptPreservesLegacyJournalAcrossRestart(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	wireEqual := func(a, b any) bool {
		t.Helper()
		left, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		right, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Equal(left, right)
	}
	m := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
	legacy, err := db.OpenSharedSpot(ctx, m.Exchange, "USDT")
	if err != nil {
		t.Fatal(err)
	}
	qty, price := decimal.NewFromInt(1), decimal.NewFromInt(100)
	quote := func() model.Quote { return model.Quote{Market: m, Bid: price, Ask: price, FetchedAt: time.Now()} }
	if _, _, err := legacy.Reserve(engine.SpotIntent{ID: "legacy", Symbol: m.Symbol, Side: "buy", Quantity: qty, Protection: price}, 1); err != nil {
		t.Fatal(err)
	}
	if fill, err := legacy.Settle("legacy", price, 2); err != nil || fill.Fill == nil {
		t.Fatalf("legacy fill: %+v, %v", fill, err)
	}
	payload, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE desktop_shared_spot SET payload=? WHERE id=?", payload, legacy.ID); err != nil {
		t.Fatal(err)
	}
	p, err := db.CreatePreview(ctx, m, "sell", qty, nil, quote())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `CREATE TRIGGER fail_spot_journal BEFORE INSERT ON desktop_spot_journal
		BEGIN SELECT RAISE(ABORT, 'fixture journal failure'); END`); err != nil {
		t.Fatal(err)
	}
	if receipt, err := db.ConfirmPreviewReceipt(ctx, p.ID, quote()); err == nil || !strings.Contains(err.Error(), "fixture journal failure") || receipt.Fill != nil {
		t.Fatalf("journal failure returned a fill: %+v, %v", receipt, err)
	}
	if after, err := db.SharedSpot(ctx, m.Exchange, "USDT"); err != nil || after == nil || !wireEqual(*after, legacy) {
		t.Fatalf("journal failure modified the wallet: %+v, %v", after, err)
	}
	if pending, err := db.Preview(ctx, p.ID); err != nil || pending.Status != "prepared" || pending.Fill != nil {
		t.Fatalf("journal failure consumed the review: %+v, %v", pending, err)
	}
	if _, err := db.db.ExecContext(ctx, "DROP TRIGGER fail_spot_journal"); err != nil {
		t.Fatal(err)
	}
	peer, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	var wg sync.WaitGroup
	receipts := make([]model.PaperPreview, 2)
	for i, conn := range []*Store{db, peer} {
		wg.Go(func() {
			var err error
			receipts[i], err = conn.ConfirmPreviewReceipt(ctx, p.ID, quote())
			if err != nil {
				t.Errorf("concurrent receipt %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if receipts[0].Fill == nil || receipts[0].Status != "confirmed" || !wireEqual(receipts[0], receipts[1]) {
		t.Fatalf("same review returned differing receipts: %+v", receipts)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	receipt, current, err := db.ConfirmPreview(ctx, p.ID, model.Quote{Market: m})
	if err != nil || !wireEqual(receipt, receipts[0]) || len(current.Orders) != 2 || len(current.Ledger) != 5 ||
		!wireEqual(current.Orders[:1], legacy.Orders) || !wireEqual(current.Ledger[:3], legacy.Ledger) ||
		!current.Balances["BTC"].Total.IsZero() || !current.Balances["USDT"].Total.Equal(decimal.New(999980, -2)) {
		t.Fatalf("legacy read did not reconstruct one sale after restart: %+v, %+v, %v", receipt, current, err)
	}
	if state, err := readSpotState(ctx, db.db, legacy.ID); err != nil || len(state.Orders) != 0 || len(state.Ledger) != 0 {
		t.Fatalf("hot wallet state still includes history: %+v, %v", state, err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE desktop_shared_spot SET payload=? WHERE id=?", payload, legacy.ID); err == nil || !strings.Contains(err.Error(), "journal-aware runtime") {
		t.Fatalf("an older writer could replace migrated wallet state: %v", err)
	}
	views, err := db.Accounts(ctx)
	if err != nil || len(views.Spot) != 1 || !reflect.DeepEqual(views.Spot[0], current) {
		t.Fatalf("account catalog disagrees with the receipt's wallet: %+v, %v", views, err)
	}
	cutoff := time.Now().UTC().Truncate(15 * time.Minute).Add(-time.Hour)
	bars := []engine.Candle{
		{Timestamp: cutoff.Add(-30 * time.Minute).UnixMilli(), Open: 1, High: 1, Low: 1, Close: 1},
		{Timestamp: cutoff.Add(-15 * time.Minute).UnixMilli(), Open: 1, High: 1, Low: 1, Close: 1},
		{Timestamp: cutoff.UnixMilli(), Open: 1, High: 1, Low: 1, Close: 1},
	}
	if _, err := peer.StartReplay(ctx, model.Dataset{Market: m, History: model.History{Bars: bars, Source: "test"}}, cutoff); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ConfirmPreviewReceipt(ctx, p.ID, model.Quote{Market: m}); !errors.Is(err, model.ErrReplay) || got.Fill != nil {
		t.Fatalf("Replay revealed a prior receipt: %+v, %v", got, err)
	}
}
