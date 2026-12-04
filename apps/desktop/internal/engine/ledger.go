package engine

import (
	"errors"
	"fmt"
	"math"

	"github.com/shopspring/decimal"
)

type Candle struct {
	Timestamp int64   `json:"timestamp"`
	Open      float64 `json:"open"`
	High      float64 `json:"high"`
	Low       float64 `json:"low"`
	Close     float64 `json:"close"`
	Volume    float64 `json:"volume"`
}

type Market struct {
	Exchange  string `json:"exchange"`
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
}

type Portfolio struct {
	Quote   decimal.Decimal `json:"quoteBalance"`
	Base    decimal.Decimal `json:"baseBalance"`
	Cost    decimal.Decimal `json:"costBasis"`
	PnL     decimal.Decimal `json:"realizedPnl"`
	FeeRate decimal.Decimal `json:"feeRate"`
}

type Fill struct {
	Side     string          `json:"side"`
	Quantity decimal.Decimal `json:"quantity"`
	Price    decimal.Decimal `json:"price"`
	Fee      decimal.Decimal `json:"fee"`
	Time     int64           `json:"timestamp"`
}

func initialPortfolio(capital, fee float64) Portfolio {
	return Portfolio{Quote: decimal.NewFromFloat(capital), FeeRate: decimal.NewFromFloat(fee)}
}

func Finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func ValidateBar(b Candle) error {
	if b.Timestamp < 0 || b.Timestamp > 9007199254740991 ||
		!Finite(b.Open) || !Finite(b.High) || !Finite(b.Low) || !Finite(b.Close) || !Finite(b.Volume) ||
		b.Low <= 0 || b.High < max(b.Open, b.Close, b.Low) || b.Low > min(b.Open, b.Close) || b.Volume < 0 {
		return errors.New("invalid OHLCV bar")
	}
	return nil
}

func ValidateHistory(bars []Candle, interval int64) error {
	if len(bars) < 2 {
		return errors.New("at least two OHLCV bars are required")
	}
	for i, bar := range bars {
		if err := ValidateBar(bar); err != nil {
			return fmt.Errorf("bar %d: %w", i, err)
		}
		if i > 0 {
			diff := bar.Timestamp - bars[i-1].Timestamp
			if diff <= 0 || (interval > 0 && diff != interval) {
				return fmt.Errorf("invalid or missing OHLCV interval at bar %d", i)
			}
		}
	}
	return nil
}

func ApplyFill(p Portfolio, fill Fill) (Portfolio, Fill, error) {
	qty, price := fill.Quantity, fill.Price
	if qty.Sign() <= 0 || !qty.Equal(qty.Truncate(12)) || price.Sign() <= 0 ||
		p.Quote.Sign() < 0 || p.Base.Sign() < 0 || p.Cost.Sign() < 0 ||
		p.FeeRate.Sign() < 0 || p.FeeRate.GreaterThan(decimal.New(5, -2)) {
		return p, fill, errors.New("invalid paper price, quantity or portfolio")
	}
	notional := qty.Mul(price).Round(8)
	if notional.IsZero() {
		return p, fill, errors.New("order notional is below simulation precision")
	}
	fill.Fee = notional.Mul(p.FeeRate).Round(8)
	switch fill.Side {
	case "buy":
		total := notional.Add(fill.Fee)
		if total.GreaterThan(p.Quote) {
			return p, fill, errors.New("insufficient paper quote balance")
		}
		p.Quote = p.Quote.Sub(total)
		p.Base = p.Base.Add(qty)
		p.Cost = p.Cost.Add(total)
	case "sell":
		if qty.GreaterThan(p.Base) {
			return p, fill, errors.New("insufficient paper base balance")
		}
		allocated := allocateCost(p.Cost, qty, p.Base, 8)
		proceeds := notional.Sub(fill.Fee)
		p.Quote = p.Quote.Add(proceeds)
		p.Base = p.Base.Sub(qty)
		p.Cost = p.Cost.Sub(allocated)
		p.PnL = p.PnL.Add(proceeds.Sub(allocated))
	default:
		return p, fill, errors.New("side must be buy or sell")
	}
	return p, fill, nil
}

func allocateCost(cost, quantity, held decimal.Decimal, places int32) decimal.Decimal {
	if quantity.Equal(held) {
		return cost
	}
	// The rounding quantum can exceed a fractional residual cost.
	return decimal.Min(cost, cost.Mul(quantity).DivRound(held, places))
}

func buyQuantity(budget, price, fee decimal.Decimal) decimal.Decimal {
	denominator := price.Mul(decimal.NewFromInt(1).Add(fee))
	units, _ := budget.QuoRem(denominator, 12)
	notional := units.Mul(price).Round(8)
	if notional.Add(notional.Mul(fee).Round(8)).GreaterThan(budget) {
		step := decimal.New(1, -8)
		units, _ = budget.Sub(step).QuoRem(denominator, 12)
		notional = units.Mul(price).Round(8)
		if notional.Add(notional.Mul(fee).Round(8)).GreaterThan(budget) {
			units = units.Sub(decimal.New(1, -12))
		}
	}
	return units
}

func protect(b Candle, stop, target *float64, atOpen, targetActive bool) (float64, string) {
	low, high := b.Low, b.High
	if atOpen {
		low, high = b.Open, b.Open
	}
	if stop != nil && low <= *stop {
		return min(b.Open, *stop), "stop-loss"
	}
	if targetActive && target != nil && high >= *target {
		return max(b.Open, *target), "take-profit"
	}
	return 0, ""
}
