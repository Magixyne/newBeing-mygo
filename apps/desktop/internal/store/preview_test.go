package store

import (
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

func TestPreviewConfirmationUpdatesSharedBalanceExactlyOnce(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	btc := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
	eth := engine.Market{Exchange: "binance", Symbol: "ETH/USDT", Timeframe: "15m"}
	d := decimal.RequireFromString
	quote := func(m engine.Market, ask string, at time.Time) model.Quote {
		return model.Quote{Market: m, Bid: d(ask).Sub(d("1")), Ask: d(ask), FetchedAt: at}
	}
	if _, err := db.CreatePreview(ctx, btc, "buy", d("1"), nil, quote(btc, "100", time.Now())); err == nil {
		t.Fatal("a review implicitly opened an account")
	}
	if _, err := db.OpenSharedSpot(ctx, btc.Exchange, "USDT"); err != nil {
		t.Fatal(err)
	}
	p, err := db.CreatePreview(ctx, btc, "buy", d("1"), nil, quote(btc, "100", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []model.Quote{
		quote(eth, "90", time.Now()),
		quote(btc, "101", time.Now()),
		quote(btc, "99", time.Now().Add(-time.Minute)),
	} {
		if _, _, err := db.ConfirmPreview(ctx, p.ID, q); err == nil {
			t.Fatalf("wrong market, adverse price or stale quote was accepted: %+v", q)
		}
	}
	initial, err := db.SharedSpot(ctx, "binance", "USDT")
	if err != nil || !initial.Balances["USDT"].Available().Equal(d("10000")) || len(initial.Orders) != 0 {
		t.Fatalf("review created a position or reservation: %v %+v", err, initial)
	}
	var confirms sync.WaitGroup
	for range 2 {
		confirms.Go(func() {
			confirmed, _, err := db.ConfirmPreview(ctx, p.ID, quote(btc, "99", time.Now()))
			if err != nil || confirmed.Fill == nil || !confirmed.Fill.Price.Equal(d("99")) {
				t.Errorf("confirm: %v %+v", err, confirmed)
			}
		})
	}
	confirms.Wait()
	accounts, err := db.Accounts(ctx)
	if err != nil || len(accounts.Spot) != 1 {
		t.Fatalf("account list: %v %+v", err, accounts)
	}
	a := accounts.Spot[0]
	if !a.Balances["BTC"].Total.Equal(d("1")) || !a.Balances["USDT"].Available().Equal(d("9900.901")) || len(a.Orders) != 1 {
		t.Fatalf("preview was filled more than once: %+v", a)
	}
	protection := d("101")
	q := quote(btc, "100", time.Now())
	s, err := db.CreatePreview(ctx, btc, "sell", d("1"), &protection, q)
	if !errors.Is(err, model.ErrPriceMoved) {
		t.Fatalf("sell floor below public bid check missing: %v %+v", err, s)
	}
	second, err := db.CreatePreview(ctx, eth, "buy", d("1"), nil, quote(eth, "99", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DismissPreview(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ConfirmPreview(ctx, second.ID, quote(eth, "99", time.Now())); err == nil {
		t.Fatal("dismissal allowed a later fill")
	}
	a2, err := db.SharedSpot(ctx, eth.Exchange, "USDT")
	if err != nil || !a2.Balances["USDT"].Available().Equal(a.Balances["USDT"].Available()) {
		t.Fatalf("same settlement did not reuse cash: %v %+v", err, a2)
	}
}

func TestPaperConfirmationPersistsOneProtectedFillAcrossRetries(t *testing.T) {
	for _, tc := range []struct {
		name, side                         string
		quantity, bound, improved, adverse int64
		explicit                           bool
	}{
		{"default-buy-cap", "buy", 1, 100, 99, 101, false},
		{"explicit-buy-cap", "buy", 3, 180, 176, 181, true},
		{"default-sell-floor", "sell", 2, 90, 91, 89, false},
		{"explicit-sell-floor", "sell", 4, 110, 114, 109, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			db, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			market := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
			d := decimal.NewFromInt
			quote := func(side string, price int64) model.Quote {
				if side == "buy" {
					return model.Quote{Market: market, Bid: d(price - 2), Ask: d(price), FetchedAt: time.Now()}
				}
				return model.Quote{Market: market, Bid: d(price), Ask: d(price + 2), FetchedAt: time.Now()}
			}
			if _, err := db.OpenSharedSpot(ctx, market.Exchange, "USDT"); err != nil {
				t.Fatal(err)
			}
			if tc.side == "sell" {
				seed, err := db.CreatePreview(ctx, market, "buy", d(10), nil, quote("buy", 75))
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := db.ConfirmPreview(ctx, seed.ID, quote("buy", 75)); err != nil {
					t.Fatal(err)
				}
			}
			account := func() engine.SpotAccount {
				t.Helper()
				a, err := db.SharedSpot(ctx, market.Exchange, "USDT")
				if err != nil || a == nil {
					t.Fatalf("read Paper wallet: %+v, %v", a, err)
				}
				return *a
			}
			before := account()
			var protection *decimal.Decimal
			reference := tc.bound
			if tc.explicit {
				bound := d(tc.bound)
				protection, reference = &bound, tc.improved
			}
			preview, err := db.CreatePreview(ctx, market, tc.side, d(tc.quantity), protection, quote(tc.side, reference))
			if err != nil || !preview.Protection.Equal(d(tc.bound)) {
				t.Fatalf("prepare protected preview: %+v, %v", preview, err)
			}
			// Only the executable side crosses the bound. The other side is still acceptable.
			if _, _, err := db.ConfirmPreview(ctx, preview.ID, quote(tc.side, tc.adverse)); !errors.Is(err, model.ErrPriceMoved) {
				t.Fatalf("adverse confirmation: %v", err)
			}
			if _, err := db.db.ExecContext(ctx, `CREATE TRIGGER fail_preview_publication BEFORE UPDATE ON desktop_previews
				BEGIN SELECT RAISE(ABORT, 'fixture preview publication failure'); END`); err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.ConfirmPreview(ctx, preview.ID, quote(tc.side, tc.bound)); err == nil || !strings.Contains(err.Error(), "fixture preview publication failure") {
				t.Fatalf("injected publication failure: %v", err)
			}
			if _, err := db.db.ExecContext(ctx, "DROP TRIGGER fail_preview_publication"); err != nil {
				t.Fatal(err)
			}
			if after := account(); !reflect.DeepEqual(after, before) {
				t.Fatalf("unpublished confirmation changed Paper wallet: %+v", after)
			}
			if persisted, err := db.Preview(ctx, preview.ID); err != nil || persisted.Status != "prepared" || persisted.Fill != nil {
				t.Fatalf("failed confirmation changed the prepared review: %+v, %v", persisted, err)
			}
			peer, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			prices := []int64{tc.bound, tc.improved}
			start := make(chan struct{})
			fills := make([]*engine.Fill, len(prices))
			var confirms sync.WaitGroup
			for i, price := range prices {
				conn := []*Store{db, peer}[i]
				confirms.Go(func() {
					<-start
					confirmed, _, err := conn.ConfirmPreview(ctx, preview.ID, quote(tc.side, price))
					if err != nil || confirmed.ID != preview.ID || confirmed.Status != "confirmed" || confirmed.Fill == nil {
						t.Errorf("confirm at %d: %+v, %v", price, confirmed, err)
						return
					}
					fills[i] = confirmed.Fill
				})
			}
			close(start)
			confirms.Wait()
			if t.Failed() {
				return
			}
			fill := fills[0]
			if !fill.Price.Equal(d(tc.bound)) && !fill.Price.Equal(d(tc.improved)) {
				t.Fatalf("fill price %s was not an admissible executable price", fill.Price)
			}
			for _, retry := range fills[1:] {
				if retry.Time != fill.Time || !retry.Price.Equal(fill.Price) || !retry.Quantity.Equal(fill.Quantity) || !retry.Fee.Equal(fill.Fee) {
					t.Fatalf("competing quote replaced the committed fill: got %+v, want %+v", retry, fill)
				}
			}
			if err := peer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			stale := quote(tc.side, tc.adverse)
			stale.FetchedAt = stale.FetchedAt.Add(-time.Minute)
			retry, _, err := db.ConfirmPreview(ctx, preview.ID, stale)
			if err != nil || retry.Fill == nil || retry.Fill.Time != fill.Time || !retry.Fill.Price.Equal(fill.Price) || !retry.Fill.Fee.Equal(fill.Fee) {
				t.Fatalf("terminal retry did not return the stored fill: %+v, %v", retry, err)
			}
			after := account()
			baseDelta := d(tc.quantity)
			notional := baseDelta.Mul(fill.Price)
			fee := notional.Div(d(1000))
			quoteDelta := notional.Add(fee).Neg()
			if tc.side == "sell" {
				baseDelta, quoteDelta = baseDelta.Neg(), notional.Sub(fee)
			}
			if fill.Side != tc.side || !fill.Quantity.Equal(d(tc.quantity)) || !fill.Fee.Equal(fee) || len(after.Orders) != len(before.Orders)+1 || len(after.Ledger) != len(before.Ledger)+2 {
				t.Fatalf("confirmation did not apply one fill and its fee: %+v, %+v", fill, after)
			}
			for asset, delta := range map[string]decimal.Decimal{"BTC": baseDelta, "USDT": quoteDelta} {
				balance := after.Balances[asset]
				if !balance.Total.Equal(before.Balances[asset].Total.Add(delta)) || !balance.Reserved.IsZero() {
					t.Fatalf("%s balance is inconsistent with one fill: %+v", asset, balance)
				}
				var count int
				for _, entry := range after.Ledger[len(before.Ledger):] {
					if entry.Asset == asset && entry.Order == preview.ID && entry.Delta.Equal(delta) {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("%s does not have exactly one matching ledger entry: %+v", asset, after.Ledger)
				}
			}
		})
	}
}
