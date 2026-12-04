package engine

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func FuzzPaperSpotPartialCostAllocation(f *testing.F) {
	f.Add(uint16(3), uint16(1), uint16(100), uint16(91))
	f.Add(uint16(99), uint16(98), uint16(1), uint16(2))
	f.Fuzz(func(t *testing.T, count, split, buy, sell uint16) {
		quantity := decimal.NewFromInt(2 + int64(count%100))
		partial := decimal.NewFromInt(1 + int64(split)%(quantity.IntPart()-1))
		buyPrice := decimal.New(1+int64(buy%1000), -4)
		sellPrice := decimal.New(1+int64(sell%1000), -4)
		initial := decimal.NewFromInt(100)
		p := Portfolio{Quote: initial, FeeRate: decimal.New(1, -3)}
		var err error
		p, _, err = ApplyFill(p, Fill{Side: "buy", Quantity: quantity, Price: buyPrice})
		if err != nil {
			t.Fatal(err)
		}
		oneClose, _, err := ApplyFill(p, Fill{Side: "sell", Quantity: quantity, Price: sellPrice})
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range []decimal.Decimal{partial, quantity.Sub(partial)} {
			before := p
			p, _, err = ApplyFill(p, Fill{Side: "sell", Quantity: part, Price: sellPrice})
			if err != nil {
				t.Fatal(err)
			}
			if p.Cost.Sign() < 0 || p.Cost.GreaterThan(before.Cost) || !p.Quote.Add(p.Cost).Equal(initial.Add(p.PnL)) {
				t.Fatalf("partial cost did not reconcile: before=%+v after=%+v", before, p)
			}
		}
		// These price, quantity, and fee grids make per-fill rounding additive.
		if !p.Base.IsZero() || !p.Cost.IsZero() || !p.Quote.Equal(oneClose.Quote) || !p.PnL.Equal(oneClose.PnL) {
			t.Fatalf("split liquidation differs from a single sale: split=%+v single=%+v", p, oneClose)
		}
	})
}

func TestPaperSpotPartialCostCannotExceedHighPrecisionBalance(t *testing.T) {
	d := decimal.RequireFromString
	p := Portfolio{Quote: d("10"), Base: d("100"), Cost: d("0.000000006")}
	initial := p.Quote.Add(p.Cost)
	for _, quantity := range []decimal.Decimal{d("99"), d("1")} {
		var err error
		p, _, err = ApplyFill(p, Fill{Side: "sell", Quantity: quantity, Price: d("1")})
		if err != nil || p.Cost.Sign() < 0 || !p.Quote.Add(p.Cost).Equal(initial.Add(p.PnL)) {
			t.Fatalf("sell %s with sub-quantum basis: %+v, %v", quantity, p, err)
		}
	}
	if !p.Cost.IsZero() || !p.Base.IsZero() {
		t.Fatalf("closed position retained a balance: %+v", p)
	}
}

func TestPaperSpotRoundedCostMayLeaveResidualInventory(t *testing.T) {
	d := decimal.RequireFromString
	initial := d("10000")
	opened, _, err := ApplyFill(Portfolio{Quote: initial, FeeRate: d("0.001")}, Fill{Side: "buy", Quantity: d("1"), Price: d("0.00000001")})
	if err != nil {
		t.Fatal(err)
	}
	partial, _, err := ApplyFill(opened, Fill{Side: "sell", Quantity: d("0.9"), Price: d("1")})
	if err != nil || !partial.Cost.IsZero() || !partial.Base.Equal(d("0.1")) {
		t.Fatalf("partial liquidation at rounded cost: %+v, %v", partial, err)
	}
	closed, _, err := ApplyFill(partial, Fill{Side: "sell", Quantity: d("0.1"), Price: d("1")})
	if err != nil || !closed.Base.IsZero() || !closed.Cost.IsZero() || !closed.Quote.Equal(d("10000.99899999")) || !closed.PnL.Equal(d("0.99899999")) {
		t.Fatalf("zero-cost residual liquidation: %+v, %v", closed, err)
	}
}

func TestPaperDerivativeSizingAndQuoteAlignment(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	d := decimal.NewFromInt
	for _, kind := range []string{"option", "future", "perpetual"} {
		for _, side := range []string{"long", "short"} {
			if kind == "option" && side == "short" {
				continue
			}
			t.Run(kind+"/"+side, func(t *testing.T) {
				for stepCount := int64(1); stepCount <= 8; stepCount++ {
					i := paperInstrument(kind, now)
					i.Size = decimal.New(2*stepCount, -2)
					leverage := int64(1)
					if kind != "option" {
						leverage = []int64{2, 4, 5, 8, 10, 16, 20, 1}[stepCount-1]
					}
					mark := d(300 + stepCount)
					q := ContractQuote{ID: i.ID, Bid: d(99), Ask: d(102), Timestamp: now.UnixMilli() - 15_000, Mark: &mark}
					executed := q.Ask
					if side == "short" {
						executed = q.Bid
					}
					o := ContractOrder{ID: "size", InstrumentID: i.ID, Action: "open", Side: side,
						Quantity: i.QuantityStep.Mul(d(stepCount)), Limit: executed, Leverage: int(leverage)}
					feeRate := decimal.New(stepCount, -3)
					notional := executed.Mul(i.Size).Mul(o.Quantity)
					fee, margin := notional.Mul(feeRate), notional.Div(d(leverage))
					a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: margin.Add(fee), FeeRate: feeRate}
					opened, fill, err := ExecuteContract(a, i, q, o, now)
					if err != nil || len(opened.Positions) != 1 || !opened.Available.IsZero() || !fill.Price.Equal(executed) ||
						!opened.Positions[0].Margin.Equal(margin) || !fill.Fee.Equal(fee) {
						t.Fatalf("opening at exact native size and budget: %+v %+v %v", opened, fill, err)
					}
					tooLarge := o
					tooLarge.Quantity = o.Quantity.Add(i.QuantityStep)
					rejectPaperContract(t, a, i, q, tooLarge, now, "insufficient balance for margin or premium and fees")
					offStep := o
					offStep.Quantity = o.Quantity.Add(decimal.New(1, -2))
					rejectPaperContract(t, a, i, q, offStep, now, "quantity violates native contract constraints")
					for _, invalid := range []ContractQuote{
						{ID: i.ID + "-different", Bid: q.Bid, Ask: q.Ask, Timestamp: q.Timestamp, Mark: &mark},
						{ID: i.ID, Bid: q.Bid, Ask: q.Ask, Timestamp: q.Timestamp - 1, Mark: &mark},
						{ID: i.ID, Bid: q.Bid, Ask: q.Ask, Timestamp: now.UnixMilli() + 1, Mark: &mark},
						{ID: i.ID, Bid: q.Bid, Ask: q.Ask, Timestamp: math.MinInt64, Mark: &mark},
						{ID: i.ID, Mark: &mark, Timestamp: q.Timestamp},
					} {
						rejectPaperContract(t, a, i, invalid, o, now, "a fresh two-sided quote for this native instrument is required")
					}
				}
			})
		}
	}
	i := paperInstrument("option", now)
	i.Tick = decimal.Zero
	i.TickSteps = []TickStep{{Above: d(99), Size: d(2)}}
	a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: d(100)}
	q := ContractQuote{ID: i.ID, Bid: d(99), Ask: d(100), Timestamp: now.UnixMilli()}
	o := ContractOrder{ID: "tick", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: i.MinQty, Limit: d(100), Leverage: 1}
	rejectPaperContract(t, a, i, q, o, now, "invalid native price tick")
	i.Tick = d(1)
	i.TickSteps = []TickStep{{Above: d(102), Size: d(5)}, {Above: d(95), Size: d(2)}}
	for _, valid := range []int64{102, 105} {
		o.Limit = d(valid)
		if _, _, err := ExecuteContract(a, i, q, o, now); err != nil {
			t.Fatalf("native tick ladder rejected %d: %v", valid, err)
		}
	}
	o.Limit = d(104)
	rejectPaperContract(t, a, i, q, o, now, "price protection violates the native price tick")
}

func TestPaperDerivativePartialCloseAllocatesMarginAndPremium(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	d := decimal.NewFromInt
	for _, kind := range []string{"option", "perpetual"} {
		for _, side := range []string{"long", "short"} {
			if kind == "option" && side == "short" {
				continue
			}
			t.Run(kind+"/"+side, func(t *testing.T) {
				for split := int64(1); split <= 9; split++ {
					i := paperInstrument(kind, now)
					capital := d(1000)
					a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: capital, FeeRate: decimal.New(1, -3)}
					leverage := 5
					if kind == "option" {
						leverage = 1
					}
					trade := func(action string, units int64, price decimal.Decimal) ContractFill {
						t.Helper()
						o := ContractOrder{ID: "test", InstrumentID: i.ID, Action: action, Side: side, Quantity: d(units), Limit: price, Leverage: leverage}
						q := ContractQuote{ID: i.ID, Bid: price, Ask: price, Timestamp: now.UnixMilli()}
						before := a
						var fill ContractFill
						var err error
						a, fill, err = ExecuteContract(a, i, q, o, now)
						if err != nil {
							t.Fatal(err)
						}
						locked := decimal.Zero
						if len(a.Positions) != 0 {
							locked = a.Positions[0].Margin
						}
						if locked.Sign() < 0 || !a.Available.Add(locked).Equal(capital.Add(a.PnL).Sub(a.Fees)) ||
							!a.PnL.Equal(before.PnL.Add(fill.PnL)) || !a.Fees.Equal(before.Fees.Add(fill.Fee)) {
							t.Fatalf("fill did not reconcile: fill=%+v before=%+v after=%+v", fill, before, a)
						}
						return fill
					}
					trade("open", 1, d(10))
					trade("open", 9, d(19+split))
					trade("open", 1, d(11))
					position := a.Positions[0]
					wrongSide := "short"
					if side == "short" {
						wrongSide = "long"
					}
					other := i
					other.NativeID += "-other"
					other.ID += "-other"
					q := ContractQuote{ID: other.ID, Bid: d(10), Ask: d(10), Timestamp: now.UnixMilli()}
					o := ContractOrder{ID: "wrong", InstrumentID: other.ID, Action: "close", Side: side, Quantity: d(1), Limit: q.Bid, Leverage: leverage}
					rejectPaperContract(t, a, other, q, o, now, "close quantity exceeds the existing position")
					if kind != "option" {
						o.Side, o.InstrumentID, q.ID = wrongSide, i.ID, i.ID
						rejectPaperContract(t, a, i, q, o, now, "close quantity exceeds the existing position")
					}
					closePrice := d(13)
					if kind == "perpetual" {
						closePrice = d(1)
						if side == "short" {
							closePrice = d(99)
						}
					}
					first := trade("close", split, closePrice)
					remaining := a.Positions[0]
					released := position.Margin.Mul(d(split)).DivRound(d(11), 32)
					if !remaining.Quantity.Equal(d(11-split)) || !remaining.Margin.Equal(position.Margin.Sub(released)) {
						t.Fatalf("partial close allocated the wrong amount: %+v", remaining)
					}
					if kind == "perpetual" && !first.PnL.Equal(released.Neg()) {
						t.Fatalf("isolated loss was not capped at released margin %s: %+v", released, first)
					}
					trade("close", 11-split, closePrice)
					if len(a.Positions) != 0 {
						t.Fatalf("full close retained positions: %+v", a.Positions)
					}
					want := position.Margin.Neg()
					if kind == "option" {
						want = want.Add(closePrice.Mul(i.Size).Mul(d(11)))
					}
					if !a.PnL.Equal(want) {
						t.Fatalf("cumulative realized PnL = %s, want %s", a.PnL, want)
					}
				}
			})
		}
	}
}

func paperInstrument(kind string, now time.Time) Instrument {
	i := Instrument{ID: "okx:" + kind + ":BTC-test", Venue: "okx", Kind: kind, NativeID: "BTC-test", Linear: true, Active: true,
		Quote: "USDT", Settle: "USDT", Size: decimal.New(25, -2), QuantityStep: decimal.New(25, -2), MinQty: decimal.New(25, -2), Tick: decimal.New(1, -1)}
	if kind != "perpetual" {
		i.Expiry = now.Add(time.Hour).UnixMilli()
	}
	if kind == "option" {
		i.Strike, i.Right = decimal.NewFromInt(100), "call"
	}
	return i
}

func rejectPaperContract(t *testing.T, a ContractAccount, i Instrument, q ContractQuote, o ContractOrder, now time.Time, detail string) {
	t.Helper()
	before := append([]ContractPosition(nil), a.Positions...)
	next, fill, err := ExecuteContract(a, i, q, o, now)
	if err == nil || err.Error() != detail || fill.ID != "" || !reflect.DeepEqual(next, a) ||
		len(before) > 0 && !reflect.DeepEqual(before, a.Positions) {
		t.Fatalf("rejected contract changed state or returned the wrong outcome: want %q, got %v, %+v %+v", detail, err, next, fill)
	}
}

func TestPaperOptionPartialCloseCannotOverreleaseSubquantumPremium(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	i := paperInstrument("option", now)
	i.Size, i.Tick = decimal.NewFromInt(1), decimal.New(1, -35)
	price := decimal.New(6, -35)
	q := ContractQuote{ID: i.ID, Bid: price, Ask: price, Timestamp: now.UnixMilli()}
	a := ContractAccount{Venue: i.Venue, Settle: i.Settle, Available: decimal.NewFromInt(1)}
	o := ContractOrder{ID: "premium", InstrumentID: i.ID, Action: "open", Side: "long", Quantity: decimal.NewFromInt(100), Limit: price, Leverage: 1}
	opened, _, err := ExecuteContract(a, i, q, o, now)
	if err != nil || len(opened.Positions) != 1 || !opened.Positions[0].Margin.Equal(decimal.New(6, -33)) {
		t.Fatalf("open sub-quantum premium: %+v, %v", opened, err)
	}
	o.ID, o.Action, o.Quantity = "partial", "close", decimal.NewFromInt(99)
	partial, _, err := ExecuteContract(opened, i, q, o, now)
	if err != nil || len(partial.Positions) != 1 || partial.Positions[0].Margin.Sign() < 0 {
		t.Fatalf("partial close overreleased premium: %+v, %v", partial, err)
	}
	o.ID, o.Quantity = "final", decimal.NewFromInt(1)
	closed, _, err := ExecuteContract(partial, i, q, o, now)
	if err != nil || len(closed.Positions) != 0 || !closed.PnL.IsZero() || !closed.Available.Equal(a.Available) {
		t.Fatalf("sub-quantum premium did not reconcile: %+v, %v", closed, err)
	}
}
