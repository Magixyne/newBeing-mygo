package engine

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

// The delayed settlement, zero-rate and missing-price regressions come from a0f962e.
func TestArbitrageFundingUsesHoldingsAndPricesAtSettlement(t *testing.T) {
	rng := rand.New(rand.NewPCG(7864, 319))
	d := decimal.NewFromInt
	for sample := range 24 {
		quantity := d(int64(2 * (1 + rng.IntN(20))))
		spec, rules := arbPropertyFixture("USDT", "USDT", d(1), quantity)
		spec.Terminal = "official-settlement"
		settlement := int64(40 + rng.IntN(80))
		at := arbPropertyStart + settlement
		rules[1].Conversion = &ConversionRule{Kind: "split", EffectiveAt: at + 3, Ratio: d(2)}
		rules[1].Funding = &FundingTerms{Interval: 50, Settlements: []int64{at}}
		spec.Conditions = []ArbCondition{{Code: "funding", Metric: "fundingPnl", Comparator: ">=", Threshold: d(0)}}
		positionSign := d(-1)
		if sample%2 == 1 {
			spec.Legs[1].Side = "buy"
			positionSign = d(1)
		}
		entry := d(int64(90 + rng.IntN(20)))
		settlementPrice := entry.Add(d(int64(1 + rng.IntN(30))))
		rate := decimal.New(int64(1+rng.IntN(9)), -3)
		if sample%4 == 0 {
			rate = rate.Neg()
		}
		if sample%3 == 0 {
			rate = d(0)
		}
		priceAtSettlement := sample%3 == 1
		accepted := priceAtSettlement || rate.IsZero()
		event := func(id string, offset int64, p EventPayload) MarketEvent {
			return arbPropertyEvent(rules[1], id, offset, p)
		}
		funding := func(id string, offset int64, currency string) MarketEvent {
			return event(id, offset, EventPayload{Kind: "funding-settlement", SettlementTime: at, Rate: rate, Currency: currency})
		}
		events := []MarketEvent{
			event("open", 0, arbPropertyBook(entry, entry.Add(d(1)), quantity)),
			funding("early", settlement-3, "USDT"),
		}
		if priceAtSettlement {
			events = append(events, event("settlement-index", settlement, EventPayload{Kind: "index", Price: settlementPrice}))
		}
		events = append(events,
			event("convert", settlement+3, EventPayload{Kind: "rule-change", SpecKey: rules[1].Key}),
			event("close", settlement+4, EventPayload{Kind: "official-settlement", Price: entry.Mul(d(2)), Currency: "USDT"}),
			event("later-mark", settlement+5, EventPayload{Kind: "mark", Price: settlementPrice.Mul(d(9))}),
			funding("wrong-currency", settlement+6, "USDC"),
		)
		run := func(events []MarketEvent) ArbReport {
			t.Helper()
			quality := InspectArbEvents(events)
			if !quality.Usable {
				t.Fatalf("sample %d: unusable fixture: %+v", sample, quality)
			}
			sim, err := NewArbEngine(spec, map[string]InstrumentRule{rules[0].Key: rules[0], rules[1].Key: rules[1]}, quality.HasDepth)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range events {
				if err := sim.Apply(ev); err != nil {
					t.Fatalf("sample %d, %s: %v", sample, ev.ID, err)
				}
			}
			return sim.Finish()
		}
		before := run(events)
		if before.FundingEvents != 0 || !before.PnL.Funding.IsZero() || before.Evidence.Funding != "invalid" || before.Findings[0].Observed != nil {
			t.Fatalf("sample %d: invalid evidence settled: %+v", sample, before)
		}
		got := run(append(events, funding("recorded", settlement+7, "USDT"), funding("duplicate", settlement+8, "USDT")))
		state, count, want := "missing", 0, d(0)
		breach := "MISSING_FUNDING_PRICE:"
		if accepted {
			state, count = "observed", 1
			want = positionSign.Mul(quantity).Mul(rules[1].Multiplier).Mul(settlementPrice).Mul(rate).Neg()
			breach = "DUPLICATE_FUNDING_SETTLEMENT:"
		}
		finding := got.Findings[0]
		if got.FundingEvents != count || got.Evidence.Funding != state || !got.PnL.Funding.Equal(want) || !got.PnL.Reconciled ||
			len(got.Accounts[1].Positions) != 0 || !got.Accounts[1].Funding.Equal(want) ||
			!slices.ContainsFunc(got.Risk.Breaches, func(b string) bool { return strings.HasPrefix(b, breach) }) ||
			accepted && (finding.Observed == nil || !finding.Observed.Equal(want)) || !accepted && finding.Observed != nil {
			t.Fatalf("sample %d: want %s funding of %s across %d settlements, got %+v", sample, state, want, count, got)
		}
	}
}

// ec89a94 covered consumption of shared depth and a0f962e covered source attribution.
func TestArbitrageBookDeltaOnlyReleasesAdditionalDepth(t *testing.T) {
	rng := rand.New(rand.NewPCG(463, 301))
	d := decimal.NewFromInt
	for sample := range 20 {
		first := d(int64(1 + rng.IntN(30)))
		added := d(int64(1 + rng.IntN(30)))
		spec, rules := arbPropertyFixture("USDT", "USDT", first, added.Add(d(1)))
		spec.Legs[0].Account, spec.Legs[0].Instrument, spec.Legs[0].Side = "hedge", rules[1].Key, "sell"
		spec.Execution.OrderDelay = int64(3 + rng.IntN(30))
		price := d(int64(90 + rng.IntN(30)))
		delay := spec.Execution.OrderDelay
		event := func(id string, offset int64, payload EventPayload) MarketEvent {
			return arbPropertyEvent(rules[1], id, offset, payload)
		}
		delta := func(id string, offset int64, size decimal.Decimal) MarketEvent {
			return event(id, offset, EventPayload{Kind: "book-delta", Side: "bid", Price: price, Quantity: size})
		}
		sim, err := NewArbEngine(spec, map[string]InstrumentRule{rules[1].Key: rules[1]}, true)
		if err != nil {
			t.Fatal(err)
		}
		for i, ev := range []MarketEvent{
			event("source-snapshot", 0, arbPropertyBook(price, price.Add(d(1)), first)),
			event("order-live", delay, EventPayload{Kind: "mark", Price: price}),
			delta("same-size", delay+1, first),
			delta("new-depth", delay+2, first.Add(added)),
		} {
			if err := sim.Apply(ev); err != nil {
				t.Fatal(err)
			}
			wantFills := [...]int{0, 1, 1, 2}
			if fills := sim.Fills(); len(fills) != wantFills[i] {
				t.Fatalf("sample %d: %s changed the fill count to %d, want %d", sample, ev.ID, len(fills), wantFills[i])
			}
		}
		fills := sim.Fills()
		if fills[0].Source != "source-snapshot" || !fills[0].Quantity.Equal(first) || fills[0].At != arbPropertyStart+delay ||
			fills[1].Source != "new-depth" || !fills[1].Quantity.Equal(added) || fills[1].At != arbPropertyStart+delay+2 {
			t.Fatalf("sample %d: fills do not reflect recorded available depth: %+v", sample, fills)
		}
		report := sim.Finish()
		if !report.Residual["BTC"].Equal(first.Add(added).Mul(rules[1].Multiplier).Neg()) || !report.Legs[1].Remaining.Equal(d(1)) {
			t.Fatalf("sample %d: incorrect residual or unfilled quantity: %+v", sample, report)
		}
	}
}

// ec89a94 separated quote sides, valuation, and terminal execution evidence.
func TestArbitrageTerminalEvidenceDoesNotInventFills(t *testing.T) {
	rng := rand.New(rand.NewPCG(825, 621))
	d := decimal.NewFromInt
	for sample := range 16 {
		spotQty, contracts := d(int64(1+rng.IntN(8))), d(int64(1+rng.IntN(30)))
		baseQty := [2]decimal.Decimal{spotQty, contracts.Mul(decimal.New(1, -1))}
		spec, rules := arbPropertyFixture("USDT", "USDT", spotQty, contracts)
		spec.Sample.EndAt = arbPropertyStart + 40_000
		price := d(int64(75 + rng.IntN(130)))
		spread := d(int64(1 + rng.IntN(3)))
		sellPrice := price.Add(spread)
		for _, terminal := range []string{"close-at-last-event", "official-settlement"} {
			spec.Terminal = terminal
			sim, err := NewArbEngine(spec, map[string]InstrumentRule{rules[0].Key: rules[0], rules[1].Key: rules[1]}, false)
			if err != nil {
				t.Fatal(err)
			}
			for i, ev := range []MarketEvent{
				arbPropertyEvent(rules[0], "irrelevant-bid", 0, EventPayload{Kind: "quote", Bid: &price}),
				arbPropertyEvent(rules[1], "irrelevant-ask", 1, EventPayload{Kind: "quote", Ask: &sellPrice}),
				arbPropertyEvent(rules[0], "buy-ask", 2, EventPayload{Kind: "quote", Ask: &price}),
				arbPropertyEvent(rules[1], "sell-bid", 3, EventPayload{Kind: "quote", Bid: &sellPrice}),
				arbPropertyEvent(rules[0], "spot-index", 4, EventPayload{Kind: "index", Price: sellPrice}),
				arbPropertyEvent(rules[1], "hedge-index", 5, EventPayload{Kind: "index", Price: price}),
			} {
				if err := sim.Apply(ev); err != nil {
					t.Fatal(err)
				}
				if i < 2 && len(sim.Fills()) != 0 {
					t.Fatalf("sample %d: wrong quote side produced a fill at %s", sample, ev.ID)
				}
			}
			before := sim.Fills()
			if len(before) != 2 || before[0].Source != "buy-ask" || !before[0].Price.Equal(price) ||
				before[1].Source != "sell-bid" || !before[1].Price.Equal(sellPrice) {
				t.Fatalf("sample %d: wrong quote-side fills: %+v", sample, before)
			}
			report := sim.Finish()
			wantPnL := spread.Mul(baseQty[0].Add(baseQty[1]))
			if len(sim.Fills()) != 2 || report.PnL.Net == nil || !report.PnL.Net.Equal(wantPnL) || !report.PnL.Reconciled || len(report.Markout) != 2 {
				t.Fatalf("sample %d: quote or index invented an exit or misvalued positions: %+v", sample, report)
			}
			for i, rule := range rules {
				prefix := "NO_TERMINAL_EXECUTABLE_BOOK:"
				if terminal == "official-settlement" {
					prefix = "MISSING_OFFICIAL_SETTLEMENT:"
				}
				markout := report.Markout[i]
				if !slices.Contains(report.Risk.Breaches, prefix+rule.Key) || markout.Instrument != rule.Key || !markout.Value.Equal(spread.Mul(baseQty[i])) {
					t.Fatalf("sample %d: incorrect terminal evidence or base-unit markout for %s: %+v", sample, rule.Key, report)
				}
			}
		}
	}
}
