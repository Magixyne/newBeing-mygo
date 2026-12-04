package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func TestSharedPaperVenueAndSettlementAccounting(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := decimal.NewFromInt
	for _, key := range [][2]string{{"binance", "USDT"}, {"binance", "USDC"}, {"okx", "USDT"}} {
		if _, err := db.OpenSharedSpot(ctx, key[0], key[1]); err != nil {
			t.Fatal(err)
		}
	}
	btc := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
	eth := engine.Market{Exchange: "binance", Symbol: "ETH/USDT", Timeframe: "1m"}
	trade := func(m engine.Market, side string, quantity, price int64) engine.SpotAccount {
		t.Helper()
		q := model.Quote{Market: m, Bid: d(price), Ask: d(price), FetchedAt: time.Now()}
		p, err := db.CreatePreview(ctx, m, side, d(quantity), nil, q)
		if err != nil {
			t.Fatal(err)
		}
		_, account, err := db.ConfirmPreview(ctx, p.ID, q)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	check := func(a engine.SpotAccount) {
		t.Helper()
		cashAndBasis, gross := a.Balances[a.Quote].Total, d(10_000)
		for _, pos := range a.Positions {
			cashAndBasis = cashAndBasis.Add(pos.Cost)
			gross = gross.Add(pos.PnL)
		}
		if !cashAndBasis.Equal(gross) {
			t.Fatalf("cash plus cost basis = %s, want initial capital plus net realized PnL %s", cashAndBasis, gross)
		}
		ledger := make(map[string]decimal.Decimal)
		for _, item := range a.Ledger {
			ledger[item.Asset] = ledger[item.Asset].Add(item.Delta)
		}
		for asset, balance := range a.Balances {
			if !balance.Reserved.IsZero() || balance.Total.Sign() < 0 || !balance.Total.Equal(ledger[asset]) {
				t.Fatalf("balance %s %+v does not reconcile against ledger balance %s", asset, balance, ledger[asset])
			}
		}
	}
	balance := d(10_000)
	for n := int64(1); n <= 8; n++ {
		buyPrice, otherPrice, sellPrice := 100+n, 200-n, 150+n
		a := trade(btc, "buy", n+1, buyPrice)
		check(a)
		buyGross := d((n + 1) * buyPrice)
		balance = balance.Sub(buyGross.Mul(decimal.New(1001, -3)))
		if !a.Balances["USDT"].Total.Equal(balance) {
			t.Fatalf("BTC bought against the wrong wallet: %s, want %s", a.Balances["USDT"].Total, balance)
		}
		a = trade(eth, "buy", 1, otherPrice)
		check(a)
		balance = balance.Sub(d(otherPrice).Mul(decimal.New(1001, -3)))
		if !a.Balances["USDT"].Total.Equal(balance) || !a.Balances["ETH"].Total.Equal(d(n)) {
			t.Fatalf("ETH did not share BTC's venue cash or accumulated the wrong base: %+v", a.Balances)
		}
		ethPosition := a.Positions[eth.Symbol]
		a = trade(btc, "sell", n, sellPrice)
		check(a)
		if !a.Balances["BTC"].Total.Equal(d(1)) || !a.Positions[btc.Symbol].Cost.Equal(d(buyPrice).Mul(decimal.New(1001, -3))) ||
			!a.Positions[eth.Symbol].Cost.Equal(ethPosition.Cost) || !a.Positions[eth.Symbol].PnL.Equal(ethPosition.PnL) {
			t.Fatalf("partial sale allocated wrong basis or changed the other position: %+v", a.Positions)
		}
		a = trade(btc, "sell", 1, sellPrice)
		check(a)
		balance = balance.Add(d((n + 1) * sellPrice).Mul(decimal.New(999, -3)))
		if !a.Balances["BTC"].Total.IsZero() || !a.Positions[btc.Symbol].Cost.IsZero() || !a.Balances["USDT"].Total.Equal(balance) {
			t.Fatalf("full sale was not reconciled: %+v", a)
		}
	}
	for _, key := range [][2]string{{"binance", "USDC"}, {"okx", "USDT"}} {
		a, err := db.SharedSpot(ctx, key[0], key[1])
		if err != nil || a == nil {
			t.Fatalf("read isolated wallet %v: %+v, %v", key, a, err)
		}
		if len(a.Balances) != 1 || len(a.Orders) != 0 || len(a.Ledger) != 1 || !a.Balances[key[1]].Available().Equal(d(10_000)) {
			t.Fatalf("writes leaked across venue or settlement to %v: %+v", key, a)
		}
	}
}

func TestPaperWalletWritesHonorReplayAcrossStoreHandles(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	wallet, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer wallet.Close()
	replays, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer replays.Close()
	d := decimal.NewFromInt
	market := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
	beforeSpot, err := wallet.OpenSharedSpot(ctx, market.Exchange, "USDT")
	if err != nil {
		t.Fatal(err)
	}
	beforeContract, err := wallet.OpenContractAccount(ctx, "okx", "USDT", d(1000))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	bars := make([]engine.Candle, 5)
	for i := range bars {
		bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * time.Minute).UnixMilli(), Open: 100, High: 110, Low: 90, Close: 102, Volume: 20}
	}
	data := model.Dataset{Market: market, History: model.History{Source: "TEST FIXTURE", Bars: bars}}
	replay, err := replays.StartReplay(ctx, data, base.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	i := engine.Instrument{ID: "okx:perpetual:BTC-USDT-SWAP", Venue: "okx", Kind: "perpetual", NativeID: "BTC-USDT-SWAP", Quote: "USDT", Settle: "USDT",
		Size: decimal.New(1, -2), MinQty: d(1), QuantityStep: d(1), Tick: d(1), Linear: true, Active: true}
	o := engine.ContractOrder{ID: "fenced", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: d(1), Limit: d(100), Leverage: 2}
	q := engine.ContractQuote{ID: i.ID, Bid: d(99), Ask: d(100), Timestamp: time.Now().UnixMilli()}
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"open Spot", func() error {
			_, err := wallet.OpenSharedSpot(ctx, "binance", "USDC")
			return err
		}},
		{"prepare Spot", func() error {
			quote := model.Quote{Market: market, Bid: d(99), Ask: d(100), FetchedAt: time.Now()}
			_, err := wallet.CreatePreview(ctx, market, "buy", d(1), nil, quote)
			return err
		}},
		{"open derivative", func() error {
			_, err := wallet.OpenContractAccount(ctx, "okx", "USDC", d(1000))
			return err
		}},
		{"fill derivative", func() error {
			_, _, err := wallet.ContractFill(ctx, i, q, o)
			return err
		}},
	} {
		if err := op.run(); !errors.Is(err, model.ErrReplay) {
			t.Fatalf("%s while Replay is active: %v", op.name, err)
		}
	}
	if _, err := replays.ReplayCommand(ctx, replay.ID, replay.Revision, model.ReplayCommand{Action: "finish"}); err != nil {
		t.Fatal(err)
	}
	accounts, err := wallet.Accounts(ctx)
	if err != nil || len(accounts.Spot) != 1 || len(accounts.Contracts) != 1 ||
		!reflect.DeepEqual(accounts.Spot[0], beforeSpot) || !reflect.DeepEqual(accounts.Contracts[0], beforeContract) {
		t.Fatalf("blocked writes changed a wallet: %+v, %v", accounts, err)
	}
	previews, err := wallet.Previews(ctx)
	if err != nil || len(previews) != 0 {
		t.Fatalf("blocked write created a review: %+v, %v", previews, err)
	}
	q.Timestamp = time.Now().UnixMilli()
	if _, fill, err := wallet.ContractFill(ctx, i, q, o); err != nil || fill.ID != o.ID {
		t.Fatalf("same derivative intent after Replay: %+v, %v", fill, err)
	}
}

func TestPaperOptionCloseAfterReopeningStore(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := decimal.NewFromInt
	i := engine.Instrument{ID: "deribit:option:BTC-test", Venue: "deribit", Kind: "option", NativeID: "BTC-test", Quote: "USD", Settle: "USDC",
		Size: d(1), MinQty: d(1), QuantityStep: d(1), Tick: d(1), Active: true, Expiry: time.Now().Add(time.Hour).UnixMilli(), Strike: d(100), Right: "call"}
	initial, err := db.OpenContractAccount(ctx, i.Venue, i.Settle, d(100))
	if err != nil {
		t.Fatal(err)
	}
	trade := func(id, action string, quantity, price int64) (engine.ContractAccount, engine.ContractFill) {
		t.Helper()
		q := engine.ContractQuote{ID: i.ID, Bid: d(price), Ask: d(price), Timestamp: time.Now().UnixMilli()}
		o := engine.ContractOrder{ID: id, InstrumentID: i.ID, Action: action, Side: "long", Quantity: d(quantity), Limit: d(price), Leverage: 1}
		account, fill, err := db.ContractFill(ctx, i, q, o)
		if err != nil {
			t.Fatal(err)
		}
		return account, fill
	}
	trade("first", "open", 1, 10)
	opened, _ := trade("second", "open", 2, 11)
	if len(opened.Positions) != 1 || !opened.Positions[0].Margin.Equal(d(32)) {
		t.Fatalf("paid premium did not persist in margin: %+v", opened.Positions)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db = reopened
	partial, _ := trade("partial", "close", 1, 12)
	if len(partial.Positions) != 1 || !partial.Available.Add(partial.Positions[0].Margin).Equal(initial.Available.Add(partial.PnL).Sub(partial.Fees)) {
		t.Fatalf("partial close lost or created premium: %+v", partial)
	}
	closed, _ := trade("final", "close", 2, 12)
	if len(closed.Positions) != 0 || !closed.PnL.Equal(d(4)) || !closed.Available.Equal(initial.Available.Add(d(4)).Sub(closed.Fees)) {
		t.Fatalf("closing a persisted lot failed to reconcile: %+v", closed)
	}
}
