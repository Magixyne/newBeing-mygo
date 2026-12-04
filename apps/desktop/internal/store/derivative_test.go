package store

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

func derivativeStoreOrder() (engine.Instrument, engine.ContractOrder, engine.ContractQuote) {
	d := decimal.RequireFromString
	i := engine.Instrument{ID: "okx:perpetual:BTC-USDT-SWAP", Venue: "okx", Kind: "perpetual", NativeID: "BTC-USDT-SWAP",
		Linear: true, Active: true, Quote: "USDT", Settle: "USDT", Size: d(".01"), QuantityStep: d(".1"), MinQty: d(".1"), Tick: d(".1")}
	o := engine.ContractOrder{ID: "paper-buy", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: d("2.5"), Limit: d("96542"), Leverage: 5}
	q := engine.ContractQuote{ID: i.ID, Bid: d("96541.8"), Ask: d("96541.9"), Timestamp: time.Now().UnixMilli()}
	return i, o, q
}

func BenchmarkDerivativeSQLite(b *testing.B) {
	for _, name := range []string{"fresh_fill", "retry"} {
		b.Run(name, func(b *testing.B) {
			ctx := b.Context()
			db, err := Open(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = db.Close() })
			i, o, q := derivativeStoreOrder()
			initial, err := db.OpenContractAccount(ctx, i.Venue, i.Settle, decimal.NewFromInt(1_000_000))
			if err != nil {
				b.Fatal(err)
			}
			if name == "retry" {
				if _, _, err := db.ContractFill(ctx, i, q, o); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				for b.Loop() {
					if _, _, err := db.ContractFill(ctx, i, q, o); err != nil {
						b.Fatal(err)
					}
				}
				return
			}
			initialBytes, err := json.Marshal(initial)
			if err != nil {
				b.Fatal(err)
			}
			key, err := contractKey(i.Venue, i.Settle)
			if err != nil {
				b.Fatal(err)
			}
			// Bounded batches keep the account and fill-table workload stable across sample lengths.
			const batch = 128
			var ids [batch]string
			for n := range ids {
				ids[n] = strconv.Itoa(n)
			}
			index := 0
			b.ReportAllocs()
			for b.Loop() {
				if index == batch {
					b.StopTimer()
					err := db.write(ctx, func(tx *sql.Tx) error {
						if _, err := tx.ExecContext(ctx, "DELETE FROM desktop_contract_fills WHERE account_id=?", key); err != nil {
							return err
						}
						_, err := tx.ExecContext(ctx, "UPDATE desktop_contract_accounts SET payload=? WHERE id=?", initialBytes, key)
						return err
					})
					if err != nil {
						b.Fatal(err)
					}
					q.Timestamp = time.Now().UnixMilli()
					index = 0
					b.StartTimer()
				}
				o.ID = ids[index]
				if _, _, err := db.ContractFill(ctx, i, q, o); err != nil {
					b.Fatal(err)
				}
				index++
			}
		})
	}
}

func TestDerivativeFillRetriesPersistedOrder(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	i, o, q := derivativeStoreOrder()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.OpenContractAccount(ctx, i.Venue, i.Settle, decimal.NewFromInt(1000)); err != nil {
		t.Fatal(err)
	}
	posted, fill, err := db.ContractFill(ctx, i, q, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	o.Quantity, o.Limit = decimal.RequireFromString("2.50"), decimal.RequireFromString("96542.00")
	account, retried, err := reopened.ContractFill(ctx, i, engine.ContractQuote{}, o)
	if err != nil || retried.ID != fill.ID || retried.Timestamp != fill.Timestamp || !retried.Price.Equal(fill.Price) ||
		!account.Available.Equal(posted.Available) || !account.Fees.Equal(posted.Fees) || len(account.Positions) != 1 || !account.Positions[0].Quantity.Equal(o.Quantity) {
		t.Fatalf("same persisted order was not returned: %+v %+v %v", account, retried, err)
	}
	o.Limit = q.Bid
	if _, _, err := reopened.ContractFill(ctx, i, q, o); err == nil || err.Error() != "duplicate derivatives order ID has different terms" {
		t.Fatalf("different terms for the same order ID: %v", err)
	}
}
