package engine

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func TestIsolatedContractLossAndNativePriceProtection(t *testing.T) {
	d := decimal.RequireFromString
	now := time.UnixMilli(1796000000000)
	i := Instrument{ID: "okx:perpetual:BTC-USDT-SWAP", Venue: "okx", Kind: "perpetual", NativeID: "BTC-USDT-SWAP",
		Linear: true, Active: true, Quote: "USDT", Settle: "USDT", Size: d(".01"), QuantityStep: d("1"), MinQty: d("1"), Tick: d(".1")}
	a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: d("100"), FeeRate: d(".001")}
	o := ContractOrder{ID: "initial", Action: "open", Side: "long", InstrumentID: i.ID, Quantity: d("10"), Limit: d("100"), Leverage: 5}
	quote := ContractQuote{ID: i.ID, Bid: d("99"), Ask: d("100"), Timestamp: now.UnixMilli()}
	opened, fill, err := ExecuteContract(a, i, quote, o, now)
	if err != nil || !opened.Available.Equal(d("97.99")) || !fill.Fee.Equal(d(".01")) || !opened.Positions[0].Margin.Equal(d("2")) {
		t.Fatalf("unexpected isolated margin fill: %+v %+v %v", opened, fill, err)
	}
	o.ID, o.Action, o.Limit = "close", "close", d("1")
	quote.Bid, quote.Ask = d("1"), d("1.1")
	closed, fill, err := ExecuteContract(opened, i, quote, o, now)
	if err != nil || len(closed.Positions) != 0 || !closed.Available.Equal(d("97.9899")) ||
		!fill.PnL.Equal(d("-2")) || !closed.PnL.Equal(d("-2")) {
		t.Fatalf("unexpected capped settlement: %+v %+v %v", closed, fill, err)
	}
	o.Limit = d("1.05")
	if _, _, err := ExecuteContract(opened, i, quote, o, now); err == nil {
		t.Fatal("invalid native tick was accepted")
	}
	o.Limit = d("1")
	if _, _, err := ExecuteContract(opened, i, quote, o, now.Add(16*time.Second)); err == nil {
		t.Fatal("stale quote was accepted")
	}
}

func TestContractMultipleMatchesExactDecimalRemainder(t *testing.T) {
	terms := []string{
		"0.0000000000000000000000000000000000001", "0.0000000000000000001", "0.0003", "0.005",
		"0.100000000000000000000000", "0.3", "1", "3", "1e19", "1e30", "9.223372036854775807",
		"9223372036854775807", "9223372036854775808", "18446744073709551615", "18446744073709551616",
		"12345678901234567890123456789012345678.9",
	}
	values := make([]decimal.Decimal, len(terms))
	for at, term := range terms {
		values[at] = decimal.RequireFromString(term)
	}
	for v, value := range values {
		for s, step := range values {
			want := value.Mod(step).IsZero()
			if got := contractMultiple(value, step); got != want {
				t.Errorf("multiple of %s at %s: got %t, want %t", terms[s], terms[v], got, want)
			}
		}
	}
}

func TestPaperDerivativeFirstEntryPreservesRoundingAndPositions(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	i := paperInstrument("option", now)
	i.Tick = decimal.New(1, -35)
	held := i
	held.ID = "unrelated"
	a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: decimal.NewFromInt(100),
		Positions: []ContractPosition{{Instrument: held, Side: "long", Quantity: decimal.NewFromInt(1)}}}
	o := ContractOrder{ID: "first", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: i.MinQty.Mul(decimal.NewFromInt(13)), Leverage: 1}
	for _, price := range []decimal.Decimal{decimal.New(113, -2), decimal.New(499, -35), decimal.New(500, -35), decimal.New(501, -35)} {
		o.Limit = price
		q := ContractQuote{ID: i.ID, Bid: price, Ask: price, Timestamp: now.UnixMilli()}
		next, fill, err := ExecuteContract(a, i, q, o, now)
		if err != nil {
			t.Fatal(err)
		}
		entry := price.Mul(o.Quantity).DivRound(o.Quantity, 32)
		if len(next.Positions) != 2 || !next.Positions[1].Entry.Equal(entry) || !fill.Price.Equal(price) {
			t.Fatalf("unexpected first entry at %s: %+v, %+v", price, next.Positions, fill)
		}
		next.Positions[0].Instrument.ID = i.ID
		if a.Positions[0].Instrument.ID != held.ID {
			t.Fatal("first entry modified the input position list")
		}
	}
}
