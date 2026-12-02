package engine

import (
	"fmt"
	"math"
)

type Side string

const (
	Flat  Side = "flat"
	Long  Side = "long"
	Short Side = "short"
)

type Parameters map[string]any

type Strategy struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Version string     `json:"version"`
	Default Parameters `json:"parameters"`
}

func Strategies() []Strategy {
	return []Strategy{
		{"sma-crossover", "Moving Average Crossover", "1.0.0", Parameters{"fastPeriod": 20.0, "slowPeriod": 50.0}},
		{"rsi-mean-reversion", "RSI Mean Reversion", "1.0.0", Parameters{"period": 14.0, "oversold": 30.0, "exitLong": 50.0}},
		{"momentum-reversal", "N-day Momentum / Reversal", "1.0.0", Parameters{"lookback": 20.0, "thresholdPct": 2.0, "reversal": false}},
	}
}

func (p Parameters) number(key string) float64 {
	v, _ := p[key].(float64)
	return v
}

func (p Parameters) flag(key string) bool {
	v, _ := p[key].(bool)
	return v
}

func (p Parameters) period(key string) int {
	return int(max(2, min(500, math.Floor(p.number(key)))))
}

func buildStrategy(id string, supplied Parameters) (Strategy, Parameters, func(Candle) Side, error) {
	for _, strategy := range Strategies() {
		if strategy.ID != id {
			continue
		}
		params := strategy.Default
		for key, raw := range supplied {
			switch value := raw.(type) {
			case float64:
				if _, ok := params[key].(float64); !ok || !Finite(value) {
					return Strategy{}, nil, nil, fmt.Errorf("invalid numeric parameter %q", key)
				}
			case bool:
				if _, ok := params[key].(bool); !ok {
					return Strategy{}, nil, nil, fmt.Errorf("invalid boolean parameter %q", key)
				}
			default:
				return Strategy{}, nil, nil, fmt.Errorf("invalid strategy parameter %q", key)
			}
			params[key] = raw
		}
		var stream func(Candle) Side
		switch id {
		case "sma-crossover":
			stream = sma(params)
		case "rsi-mean-reversion":
			stream = rsi(params)
		case "momentum-reversal":
			stream = momentum(params)
		}
		return strategy, params, stream, nil
	}
	return Strategy{}, nil, nil, fmt.Errorf("unknown built-in strategy %q", id)
}

func sma(p Parameters) func(Candle) Side {
	fast, slow := p.period("fastPeriod"), p.period("slowPeriod")
	closes := make([]float64, slow)
	count := 0
	// Sum in chronological order, matching the reference signal when the two
	// moving averages are close enough that addition order can affect the side.
	average := func(period int) float64 {
		sum := 0.0
		for i := count - period; i < count; i++ {
			sum += closes[i%slow]
		}
		return sum / float64(period)
	}
	return func(bar Candle) Side {
		closes[count%slow] = bar.Close
		count++
		if count < slow || fast >= slow {
			return Flat
		}
		if average(fast) > average(slow) {
			return Long
		}
		return Flat
	}
}

func rsi(p Parameters) func(Candle) Side {
	period := p.period("period")
	oversold, exitLong := p.number("oversold"), p.number("exitLong")
	state := Flat
	count := 0
	var last, gain, loss float64
	return func(bar Candle) Side {
		i := count
		count++
		change := bar.Close - last
		last = bar.Close
		if i == 0 {
			return Flat
		}
		up, down := max(0, change), max(0, -change)
		switch {
		case i < period:
			gain += up
			loss += down
			return Flat
		case i == period:
			gain = (gain + up) / float64(period)
			loss = (loss + down) / float64(period)
		default:
			gain = (gain*float64(period-1) + up) / float64(period)
			loss = (loss*float64(period-1) + down) / float64(period)
		}
		value := 50.0
		if loss > 0 {
			value = 100 - 100/(1+gain/loss)
		} else if gain > 0 {
			value = 100
		}
		switch {
		case state == Flat && value <= oversold:
			state = Long
		case state == Long && value >= exitLong:
			state = Flat
		}
		return state
	}
}

func momentum(p Parameters) func(Candle) Side {
	n := p.period("lookback") + 1
	closes := make([]float64, n)
	threshold := max(0, p.number("thresholdPct")) / 100
	count := 0
	bull, bear := Long, Flat
	if p.flag("reversal") {
		bull, bear = bear, bull
	}
	return func(bar Candle) Side {
		closes[count%n] = bar.Close
		count++
		if count < n {
			return Flat
		}
		move := bar.Close/closes[count%n] - 1
		if move >= threshold {
			return bull
		}
		if move <= -threshold {
			return bear
		}
		return Flat
	}
}
