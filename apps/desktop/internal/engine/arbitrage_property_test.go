package engine

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

const arbPropertyStart int64 = 1_760_000_000_000

func arbPropertyFixture(spotCurrency, hedgeCurrency string, spotQty, hedgeQty decimal.Decimal) (ArbSpec, [2]InstrumentRule) {
	one := decimal.NewFromInt(1)
	spot := InstrumentRule{
		Key: "binance:BTC" + spotCurrency, Product: "BTC" + spotCurrency, Venue: "binance", Underlying: "BTC",
		Quote: spotCurrency, Settle: spotCurrency, MarketType: "spot", QuantityUnit: "base", Multiplier: one, QuantityStep: one, PriceTick: one,
	}
	hedge := InstrumentRule{
		Key: "okx:BTC-" + hedgeCurrency + "-SWAP", Product: "BTC-" + hedgeCurrency + "-SWAP", Venue: "okx", Underlying: "BTC",
		Quote: hedgeCurrency, Settle: hedgeCurrency, MarketType: "perpetual", QuantityUnit: "contract", Multiplier: decimal.New(1, -1), QuantityStep: one, PriceTick: one,
	}
	capital := decimal.NewFromInt(100_000)
	spec := ArbSpec{ArbDraft: ArbDraft{
		Sample: &Sample{StartAt: arbPropertyStart, EndAt: arbPropertyStart + 1_000},
		Legs: []ArbLeg{
			{ID: "spot-entry", Account: "spot", Instrument: spot.Key, Side: "buy", Quantity: spotQty, OrderType: "market"},
			{ID: "hedge-entry", Account: "hedge", Instrument: hedge.Key, Side: "sell", Quantity: hedgeQty, OrderType: "market"},
		},
		Capital: []ArbCapital{
			{Account: "spot", Venue: spot.Venue, Currency: spotCurrency, Amount: capital},
			{Account: "hedge", Venue: hedge.Venue, Currency: hedgeCurrency, Amount: capital},
		},
		Execution: ArbExecution{Queue: "trade-through"}, Terminal: "leave-open",
		Policy:   ArbPolicy{FailurePolicy: "hold-and-flag"},
		Evidence: ArbEvidence{Dataset: "test-fixture", Instruments: "observed", Depth: "observed", FX: "missing"},
	}}
	return spec, [2]InstrumentRule{spot, hedge}
}

func arbPropertyBook(bid, ask, quantity decimal.Decimal) EventPayload {
	return EventPayload{
		Kind: "book-snapshot",
		Bids: []BookLevel{{Price: bid, Quantity: quantity}},
		Asks: []BookLevel{{Price: ask, Quantity: quantity}},
	}
}

func arbPropertyEvent(rule InstrumentRule, id string, offset int64, payload EventPayload) MarketEvent {
	precision := int64(1)
	return MarketEvent{
		ID: id, Instrument: rule.Key, Venue: rule.Venue, Kind: payload.Kind, Payload: payload,
		ObservedAt: arbPropertyStart + offset, Provenance: "test-fixture", Quality: "ok", TimePrecision: &precision,
	}
}

// The recorded-trade, resting-price, and independent-leg rules are documented
// in docs/arbitrage-lab.md and the book-fill path is covered by the native store tests.
func TestArbitrageMakerFillsUseQualifyingTradesIndependently(t *testing.T) {
	rng := rand.New(rand.NewPCG(82, 5589))
	d := decimal.NewFromInt
	one := d(1)
	for sample := range 32 {
		step := decimal.New(int64(1+rng.IntN(8)), -1)
		filled := step.Mul(d(int64(1 + rng.IntN(8))))
		spotQty := filled.Add(step.Mul(d(3)))
		hedgeQty := d(int64(1 + rng.IntN(20)))
		spec, rules := arbPropertyFixture("USDT", "USDT", spotQty, hedgeQty)
		rules[0].QuantityStep = step
		spotLimit := d(int64(64 + rng.IntN(128)))
		hedgeLimit := spotLimit.Add(d(int64(2 + rng.IntN(16))))
		spec.Legs[0].Limit, spec.Legs[1].Limit = &spotLimit, &hedgeLimit
		for i := range spec.Legs {
			spec.Legs[i].OrderType, spec.Legs[i].PostOnly = "limit", true
		}
		delay := int64(5 + rng.IntN(15))
		spec.Execution.OrderDelay = delay
		spec.Execution.Maker = decimal.New(int64(1+rng.IntN(9)), -3)
		spec.Execution.Slippage = decimal.New(1, -2)
		trade := func(leg int, id, tradeID string, offset int64, aggressor string, price, quantity decimal.Decimal) MarketEvent {
			return arbPropertyEvent(rules[leg], id, offset, EventPayload{
				Kind: "trade", TradeID: tradeID, Price: price, Quantity: quantity, Aggressor: aggressor,
			})
		}
		throughSpot := spotLimit.Sub(one)
		before := []MarketEvent{
			arbPropertyEvent(rules[0], "spot-book", 0, arbPropertyBook(throughSpot, spotLimit.Add(one), d(50))),
			arbPropertyEvent(rules[1], "hedge-book", 1, arbPropertyBook(hedgeLimit.Sub(one), hedgeLimit.Add(one), d(50))),
			trade(0, "pre-order", "pre-order", delay-1, "sell", throughSpot, spotQty),
			arbPropertyEvent(rules[0], "live-spot-book", delay, arbPropertyBook(throughSpot, spotLimit.Add(one), d(50))),
			arbPropertyEvent(rules[0], "book-moves-through", delay+1, arbPropertyBook(throughSpot.Sub(one), throughSpot, d(50))),
			trade(0, "same-side", "same-side", delay+2, "buy", throughSpot, spotQty),
			trade(0, "unknown-side", "unknown-side", delay+3, "unknown", throughSpot, spotQty),
			trade(0, "touch-only", "touch-only", delay+4, "sell", spotLimit, spotQty),
			trade(0, "worse-price", "worse-price", delay+5, "sell", spotLimit.Add(one), spotQty),
			trade(1, "another-venue", "another-venue", delay+6, "sell", throughSpot, spotQty),
			trade(0, "stale-trade", "stale-trade", delay+7, "sell", throughSpot, spotQty),
		}
		before[len(before)-1].Quality = "stale"
		spotTrade := trade(0, "qualifying-spot-trade", "shared-native-id", delay+8, "sell", throughSpot, filled.Add(step.Div(d(2))))
		duplicate := trade(0, "duplicate-spot-trade", "shared-native-id", delay+9, "sell", throughSpot, spotQty)
		hedgeTrade := trade(1, "qualifying-hedge-trade", "shared-native-id", delay+10, "buy", hedgeLimit.Add(one), hedgeQty)
		quality := InspectArbEvents(append(before, spotTrade, duplicate, hedgeTrade))
		if !quality.Usable || !quality.HasDepth || !quality.HasTrades {
			t.Fatalf("sample %d: invalid event fixture: %+v", sample, quality)
		}
		sim, err := NewArbEngine(spec, map[string]InstrumentRule{rules[0].Key: rules[0], rules[1].Key: rules[1]}, quality.HasDepth)
		if err != nil {
			t.Fatalf("sample %d: %v", sample, err)
		}
		apply := func(event MarketEvent) {
			t.Helper()
			if err := sim.Apply(event); err != nil {
				t.Fatalf("sample %d: %s: %v", sample, event.ID, err)
			}
		}
		for _, event := range before {
			apply(event)
			if fills := sim.Fills(); len(fills) != 0 {
				t.Fatalf("sample %d: unqualified event %s produced fills: %+v", sample, event.ID, fills)
			}
		}
		check := func(index int, source MarketEvent, quantity, limit decimal.Decimal) {
			t.Helper()
			fills := sim.Fills()
			if len(fills) != index+1 {
				t.Fatalf("sample %d: %s should fill only its own leg, got %+v", sample, source.ID, fills)
			}
			fill, leg := fills[index], spec.Legs[index]
			fee := quantity.Mul(limit).Mul(rules[index].Multiplier).Mul(spec.Execution.Maker)
			if fill.Order != leg.ID || fill.Account != leg.Account || fill.Instrument != leg.Instrument || fill.Side != leg.Side ||
				fill.Source != source.ID || fill.At != source.ObservedAt || fill.Liquidity != "maker" || fill.Reason != "trade" ||
				!fill.Price.Equal(limit) || !fill.Quantity.Equal(quantity) || !fill.Fee.Equal(fee) || !fill.Slippage.IsZero() {
				t.Fatalf("sample %d: %s: want qualifying fill of %s at %s with fee %s, got %+v", sample, source.ID, quantity, limit, fee, fill)
			}
		}
		apply(spotTrade)
		check(0, spotTrade, filled, spotLimit)
		apply(duplicate)
		check(0, spotTrade, filled, spotLimit)
		apply(hedgeTrade)
		check(1, hedgeTrade, hedgeQty, hedgeLimit)

		report := sim.Finish()
		residual := filled.Sub(hedgeQty.Mul(rules[1].Multiplier))
		if !report.Legs[0].Remaining.Equal(spotQty.Sub(filled)) || report.Legs[0].Status != "cancelled" ||
			report.Legs[1].Status != "filled" || !report.Residual["BTC"].Equal(residual) {
			t.Fatalf("sample %d: independent evidence left unexpected legs or residual: legs=%+v residual=%v", sample, report.Legs, report.Residual)
		}
	}
}

func TestArbitrageMixedSettlementsKeepNativeLedgers(t *testing.T) {
	rng := rand.New(rand.NewPCG(651, 201))
	d := decimal.NewFromInt
	currencies := [][2]string{{"USDT", "USD"}, {"USDC", "USDT"}, {"USD", "USD1"}}
	for sample := range 24 {
		pair := currencies[sample%len(currencies)]
		spotQty, hedgeQty := d(int64(1+rng.IntN(9))), d(int64(1+rng.IntN(90)))
		spec, rules := arbPropertyFixture(pair[0], pair[1], spotQty, hedgeQty)
		byKey := map[string]InstrumentRule{rules[0].Key: rules[0], rules[1].Key: rules[1]}
		for _, evidence := range []string{"missing", "assumed"} {
			spec.Evidence.FX = evidence
			if _, err := NewArbEngine(spec, byKey, true); err == nil || !strings.Contains(err.Error(), "FX evidence") {
				t.Fatalf("sample %d: mixed settlement with %s FX must fail the evidence gate, got %v", sample, evidence, err)
			}
		}
		// The native spec takes an evidence declaration. Even with it, the
		// engine has no rate to apply and must retain separate native ledgers.
		spec.Evidence.FX = "observed"
		spec.Execution.Taker = decimal.New(int64(1+rng.IntN(9)), -3)
		sim, err := NewArbEngine(spec, byKey, true)
		if err != nil {
			t.Fatalf("sample %d: %v", sample, err)
		}
		buy, sell := d(int64(80+rng.IntN(100))), d(int64(80+rng.IntN(100)))
		spotMark, hedgeMark := buy.Add(d(3)), sell.Add(d(7))
		for _, event := range []MarketEvent{
			arbPropertyEvent(rules[0], "spot-book", 0, arbPropertyBook(buy.Sub(d(1)), buy, spotQty)),
			arbPropertyEvent(rules[1], "hedge-book", 1, arbPropertyBook(sell, sell.Add(d(1)), hedgeQty)),
			arbPropertyEvent(rules[0], "spot-mark", 2, EventPayload{Kind: "mark", Price: spotMark}),
			arbPropertyEvent(rules[1], "hedge-mark", 3, EventPayload{Kind: "mark", Price: hedgeMark}),
		} {
			if err := sim.Apply(event); err != nil {
				t.Fatalf("sample %d: %s: %v", sample, event.ID, err)
			}
		}
		report := sim.Finish()
		pnl := report.PnL
		if pnl.Net != nil || pnl.Currency != nil || pnl.Comparable || pnl.Reconciled || !report.Costs.Unavailable || len(pnl.ByCurrency) != 2 ||
			pnl.Note == nil || !strings.Contains(*pnl.Note, "Multiple settlement currencies") {
			t.Fatalf("sample %d: expected two marked native ledgers without an aggregate: %+v", sample, pnl)
		}
		heldHedge := hedgeQty.Mul(rules[1].Multiplier)
		spotFee := buy.Mul(spotQty).Mul(spec.Execution.Taker)
		hedgeFee := sell.Mul(heldHedge).Mul(spec.Execution.Taker)
		spot, hedge := pnl.ByCurrency[pair[0]], pnl.ByCurrency[pair[1]]
		if !spot.Prices.Equal(d(3).Mul(spotQty)) || !spot.Fees.Equal(spotFee) ||
			!spot.CashDelta.Equal(buy.Mul(spotQty).Add(spotFee).Neg()) || !spot.PositionDelta.Equal(spotMark.Mul(spotQty)) ||
			!hedge.Prices.Equal(d(-7).Mul(heldHedge)) || !hedge.Fees.Equal(hedgeFee) ||
			!hedge.CashDelta.Equal(hedgeFee.Neg()) || !hedge.PositionDelta.Equal(hedge.Prices) {
			t.Fatalf("sample %d: unexpected native-currency flows: %v", sample, pnl.ByCurrency)
		}
		encoded, err := json.Marshal(pnl)
		if err != nil {
			t.Fatalf("sample %d: marshal mixed PnL: %v", sample, err)
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &wire); err != nil {
			t.Fatalf("sample %d: decode mixed PnL: %v", sample, err)
		}
		for _, field := range []string{"currency", "netPnl", "pricePnl", "fees", "funding", "borrowFees", "cashDelta", "positionValueDelta"} {
			if string(wire[field]) != "null" {
				t.Fatalf("sample %d: mixed settlement field %s must be null, got %q", sample, field, string(wire[field]))
			}
		}
	}
}
