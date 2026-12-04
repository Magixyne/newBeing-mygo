package store

import (
	"errors"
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
