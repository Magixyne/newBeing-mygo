package engine

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func benchmarkContract() (Instrument, ContractOrder, ContractQuote, ContractAccount, time.Time) {
	d := decimal.RequireFromString
	now := time.UnixMilli(1796000000000)
	i := Instrument{ID: "okx:perpetual:BTC-USDT-SWAP", Venue: "okx", Kind: "perpetual", NativeID: "BTC-USDT-SWAP",
		Linear: true, Active: true, Quote: "USDT", Settle: "USDT", Size: d(".01"), QuantityStep: d(".1"), MinQty: d(".1"), Tick: d(".1")}
	o := ContractOrder{ID: "paper-buy", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: d("2.5"), Limit: d("96542"), Leverage: 5}
	q := ContractQuote{ID: i.ID, Bid: d("96541.8"), Ask: d("96541.9"), Timestamp: now.UnixMilli()}
	a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: d("10000"), FeeRate: d(".001")}
	return i, o, q, a, now
}

func BenchmarkDerivativeValidation(b *testing.B) {
	i, order, _, _, now := benchmarkContract()
	b.Run("perpetual", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := i.validate(order, now); err != nil {
				b.Fatal(err)
			}
		}
	})

	d := decimal.RequireFromString
	i = Instrument{ID: "deribit:option:BTC-fixture", Venue: "deribit", Kind: "option", NativeID: "BTC-fixture",
		Active: true, Quote: "USD", Settle: "BTC", Size: d("1"), QuantityStep: d(".100000000000000000000000"), MinQty: d(".1"), Tick: d(".0001"),
		TickSteps: []TickStep{{Above: d(".005"), Size: d(".0005")}, {Above: d(".02"), Size: d(".001")}},
		Expiry: now.Add(time.Hour).UnixMilli(), Strike: d("97500"), Right: "call"}
	order.InstrumentID, order.Quantity, order.Limit, order.Leverage = i.ID, d(".3"), d(".021"), 1
	b.Run("option_tick_ladder", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := i.validate(order, now); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkDerivativeFill(b *testing.B) {
	i, order, quote, empty, now := benchmarkContract()
	opened, _, err := ExecuteContract(empty, i, quote, order, now)
	if err != nil {
		b.Fatal(err)
	}
	unrelated := opened.Positions[0]
	unrelated.Side = "short"
	opened.Positions = append(opened.Positions, unrelated)
	closing := order
	closing.Action, closing.Limit = "close", quote.Bid
	for _, tc := range []struct {
		name    string
		account ContractAccount
		order   ContractOrder
	}{
		{"fresh_open", empty, order},
		{"scale_in", opened, order},
		{"full_close", opened, closing},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := ExecuteContract(tc.account, i, quote, tc.order, now); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
