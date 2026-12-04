package engine

import (
	"errors"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/shopspring/decimal"
)

type TickStep struct {
	Above decimal.Decimal `json:"abovePrice"`
	Size  decimal.Decimal `json:"tick"`
}

type Instrument struct {
	ID           string          `json:"id"`
	Venue        string          `json:"venue"`
	NativeID     string          `json:"nativeId"`
	Kind         string          `json:"kind"`
	Base         string          `json:"base"`
	Quote        string          `json:"quote"`
	Settle       string          `json:"settle"`
	Size         decimal.Decimal `json:"contractSize"`
	QuantityStep decimal.Decimal `json:"quantityStep"`
	MinQty       decimal.Decimal `json:"minContracts"`
	Tick         decimal.Decimal `json:"priceTick"`
	TickSteps    []TickStep      `json:"priceTickSteps,omitempty"`
	Expiry       int64           `json:"expiry,omitempty"`
	Strike       decimal.Decimal `json:"strike,omitempty"`
	Right        string          `json:"optionRight,omitempty"`
	Linear       bool            `json:"linear"`
	Active       bool            `json:"active"`
}

type ContractQuote struct {
	ID        string           `json:"instrumentId"`
	Bid       decimal.Decimal  `json:"bid"`
	Ask       decimal.Decimal  `json:"ask"`
	Timestamp int64            `json:"timestamp"`
	Mark      *decimal.Decimal `json:"mark,omitempty"`
	Index     *decimal.Decimal `json:"index,omitempty"`
}

type ContractOrder struct {
	ID           string          `json:"clientOrderId"`
	InstrumentID string          `json:"instrumentId"`
	Action       string          `json:"action"`
	Side         string          `json:"side"`
	Quantity     decimal.Decimal `json:"quantity"`
	Limit        decimal.Decimal `json:"priceProtection"`
	Leverage     int             `json:"leverage"`
}

type ContractFill struct {
	ContractOrder
	Price     decimal.Decimal `json:"fillPrice"`
	Fee       decimal.Decimal `json:"fee"`
	PnL       decimal.Decimal `json:"realizedPnl"`
	Timestamp int64           `json:"createdAt"`
}

type ContractPosition struct {
	Instrument Instrument      `json:"instrument"`
	Side       string          `json:"side"`
	Quantity   decimal.Decimal `json:"quantity"`
	Entry      decimal.Decimal `json:"entryPrice"`
	Margin     decimal.Decimal `json:"margin"`
	Leverage   int             `json:"leverage"`
}

type ContractAccount struct {
	Venue     string             `json:"venue"`
	Settle    string             `json:"settle"`
	Available decimal.Decimal    `json:"available"`
	PnL       decimal.Decimal    `json:"realizedPnl"`
	Fees      decimal.Decimal    `json:"feesPaid"`
	FeeRate   decimal.Decimal    `json:"feeRate"`
	Positions []ContractPosition `json:"positions"`
}

func (i Instrument) validate(o ContractOrder, now time.Time) error {
	if !i.Active || i.ID != o.InstrumentID || i.ID != i.Venue+":"+i.Kind+":"+i.NativeID ||
		i.NativeID == "" || i.Expiry != 0 && i.Expiry <= now.UnixMilli() ||
		i.Kind != "perpetual" && i.Expiry == 0 || i.Size.Sign() <= 0 {
		return errors.New("an active matching native instrument with valid settlement terms is required")
	}
	if o.ID == "" || o.Action != "open" && o.Action != "close" || o.Side != "long" && o.Side != "short" ||
		o.Leverage < 1 || o.Leverage > 20 || o.Quantity.Sign() <= 0 || o.Limit.Sign() <= 0 {
		return errors.New("invalid derivative Paper order")
	}
	switch i.Kind {
	case "option":
		if o.Side != "long" || o.Leverage != 1 || i.Strike.Sign() <= 0 || i.Right != "call" && i.Right != "put" {
			return errors.New("options support only 1× long entries and closes")
		}
	case "perpetual", "future":
		if !i.Linear || i.Quote != i.Settle {
			return errors.New("only isolated linear contracts settled in quote currency are supported")
		}
	default:
		return errors.New("unsupported derivatives product")
	}
	if i.QuantityStep.Sign() <= 0 || i.MinQty.Sign() <= 0 || o.Quantity.LessThan(i.MinQty) || !contractMultiple(o.Quantity, i.QuantityStep) {
		return errors.New("quantity violates native contract constraints")
	}
	tick := i.Tick
	if tick.Sign() <= 0 {
		return errors.New("invalid native price tick")
	}
	threshold := -1
	for at, step := range i.TickSteps {
		if step.Size.Sign() <= 0 || step.Above.Sign() < 0 {
			return errors.New("invalid native price tick step")
		}
		if o.Limit.GreaterThan(step.Above) && (threshold < 0 || step.Above.GreaterThan(i.TickSteps[threshold].Above)) {
			tick, threshold = step.Size, at
		}
	}
	if !contractMultiple(o.Limit, tick) {
		return errors.New("price protection violates the native price tick")
	}
	return nil
}

var contractPowersOfTen = [...]uint64{
	1, 10, 100, 1_000, 10_000, 100_000, 1_000_000, 10_000_000, 100_000_000, 1_000_000_000,
	10_000_000_000, 100_000_000_000, 1_000_000_000_000, 10_000_000_000_000, 100_000_000_000_000,
	1_000_000_000_000_000, 10_000_000_000_000_000, 100_000_000_000_000_000, 1_000_000_000_000_000_000, 10_000_000_000_000_000_000,
}

const contractCoefficientExponent = 32

var contractCoefficientLimits = func() [2*contractCoefficientExponent + 1]decimal.Decimal {
	var limits [2*contractCoefficientExponent + 1]decimal.Decimal
	for at := range limits {
		limits[at] = decimal.New(math.MaxInt64, int32(at)-contractCoefficientExponent)
	}
	return limits
}()

func fitsContractCoefficient(value decimal.Decimal) bool {
	// A same-exponent comparison bounds the coefficient without copying it.
	at := int64(value.Exponent()) + contractCoefficientExponent
	return at >= 0 && at < int64(len(contractCoefficientLimits)) && value.Cmp(contractCoefficientLimits[at]) <= 0
}

// contractMultiple checks positive order terms without rounding or narrowing large coefficients.
func contractMultiple(value, step decimal.Decimal) bool {
	difference := int64(value.Exponent()) - int64(step.Exponent())
	if difference > -int64(len(contractPowersOfTen)) && difference < int64(len(contractPowersOfTen)) &&
		fitsContractCoefficient(value) && fitsContractCoefficient(step) {
		numerator, divisor := uint64(value.CoefficientInt64()), uint64(step.CoefficientInt64())
		if difference >= 0 {
			hi, lo := bits.Mul64(numerator, contractPowersOfTen[difference])
			return bits.Rem64(hi, lo, divisor) == 0
		}
		scale := contractPowersOfTen[-difference]
		return numerator%scale == 0 && numerator/scale%divisor == 0
	}
	return value.Mod(step).IsZero()
}

func ExecuteContract(a ContractAccount, i Instrument, q ContractQuote, o ContractOrder, now time.Time) (ContractAccount, ContractFill, error) {
	if a.Venue != i.Venue || a.Settle != i.Settle || a.Available.Sign() < 0 || a.FeeRate.Sign() < 0 || a.FeeRate.GreaterThan(decimal.New(1, -1)) {
		return a, ContractFill{}, errors.New("isolated settlement account does not match the contract")
	}
	if err := i.validate(o, now); err != nil {
		return a, ContractFill{}, err
	}
	atMillis := now.UnixMilli()
	if q.ID != i.ID || q.Bid.Sign() <= 0 || q.Ask.LessThan(q.Bid) || q.Timestamp <= 0 || q.Timestamp > atMillis || atMillis-q.Timestamp > 15_000 {
		return a, ContractFill{}, errors.New("a fresh two-sided quote for this native instrument is required")
	}
	buy := (o.Action == "open") == (o.Side == "long")
	price := q.Bid
	if buy {
		price = q.Ask
	}
	if buy && price.GreaterThan(o.Limit) || !buy && price.LessThan(o.Limit) {
		return a, ContractFill{}, errors.New("buy ceiling or sell floor exceeded")
	}
	at := -1
	for n := range a.Positions {
		p := &a.Positions[n]
		if p.Instrument.ID == i.ID && p.Side == o.Side {
			at = n
			break
		}
	}
	position := ContractPosition{Instrument: i, Side: o.Side, Leverage: o.Leverage}
	if at >= 0 {
		position = a.Positions[at]
		if !position.Instrument.Size.Equal(i.Size) || position.Instrument.Expiry != i.Expiry || position.Leverage != o.Leverage {
			return a, ContractFill{}, errors.New("use the original size, maturity and leverage for the existing position")
		}
	}
	notional := o.Quantity.Mul(i.Size).Mul(price)
	fee := notional.Mul(a.FeeRate)
	pnl := decimal.Zero
	next := a
	if o.Action == "open" {
		margin := notional
		if i.Kind != "option" {
			margin = margin.DivRound(decimal.NewFromInt(int64(o.Leverage)), 32)
		}
		next.Available = a.Available.Sub(margin).Sub(fee)
		if next.Available.Sign() < 0 {
			return a, ContractFill{}, errors.New("insufficient balance for margin or premium and fees")
		}
		if at < 0 {
			position.Entry = price.Round(32)
			position.Quantity, position.Margin = o.Quantity, margin
			next.Positions = make([]ContractPosition, len(a.Positions)+1)
			copy(next.Positions, a.Positions)
			next.Positions[len(a.Positions)] = position
		} else {
			total := position.Quantity.Add(o.Quantity)
			position.Entry = position.Entry.Mul(position.Quantity).Add(price.Mul(o.Quantity)).DivRound(total, 32)
			position.Quantity, position.Margin = total, position.Margin.Add(margin)
			next.Positions = slices.Clone(a.Positions)
			next.Positions[at] = position
		}
	} else {
		if at < 0 || o.Quantity.GreaterThan(position.Quantity) {
			return a, ContractFill{}, errors.New("close quantity exceeds the existing position")
		}
		released := allocateCost(position.Margin, o.Quantity, position.Quantity, 32)
		returned := notional
		if i.Kind == "option" {
			pnl = returned.Sub(released)
		} else {
			pnl = price.Sub(position.Entry).Mul(o.Quantity).Mul(i.Size)
			if o.Side == "short" {
				pnl = pnl.Neg()
			}
			pnl = decimal.Max(pnl, released.Neg())
			returned = released.Add(pnl)
		}
		next.Available = a.Available.Add(returned).Sub(fee)
		if next.Available.Sign() < 0 {
			return a, ContractFill{}, errors.New("insufficient settlement balance to pay closing fees")
		}
		next.Positions = slices.Clone(a.Positions)
		position.Quantity, position.Margin = position.Quantity.Sub(o.Quantity), position.Margin.Sub(released)
		if position.Quantity.IsZero() {
			next.Positions = slices.Delete(next.Positions, at, at+1)
		} else {
			next.Positions[at] = position
		}
	}
	next.PnL, next.Fees = a.PnL.Add(pnl), a.Fees.Add(fee)
	return next, ContractFill{ContractOrder: o, Price: price, Fee: fee, PnL: pnl, Timestamp: atMillis}, nil
}
