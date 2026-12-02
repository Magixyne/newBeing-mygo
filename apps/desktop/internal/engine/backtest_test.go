package engine

import (
	"context"
	"math"
	"strings"
	"testing"
)

const intervalMillis = int64(900000)

func referenceBars() []Candle {
	bars := make([]Candle, 160)
	for i := range bars {
		close := 100 + float64(min(i%48, 48-i%48))*2 + float64(i%3)*0.25
		delta := 0.5
		if i%2 != 0 {
			delta = -0.5
		}
		open := close + delta
		bars[i] = Candle{
			Timestamp: 1760000100000 + intervalMillis*int64(i),
			Open:      open, Close: close, High: max(open, close) + 0.75, Low: min(open, close) - 0.75, Volume: float64(100 + i),
		}
	}
	return bars
}

func TestReferenceSpotBacktest(t *testing.T) {
	// Oracles from packages/core/dist/index.js at a0f962e, using referenceBars
	// with identical 15m timestamps, fees, slippage and protective exits.
	cases := []struct {
		strategy              string
		equity, fee, sharpe   float64
		count                 int
		firstOpen, firstClose int64
		signals               string
	}{
		{"sma-crossover", 8778.60608542, 43.94799026, -100.22086182538138, 12, 71, 77, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffllllllllllllllllllllllllffffffffffffffffffffffffllllllllllllllllllllllllffffffffffffffffff"},
		{"rsi-mean-reversion", 10067.97068684, 47.6930683, 4.087003566914929, 12, 42, 45, "fffffffffffffffffffffffffffffffffffffffffllllllllllllllfffffffffffffffffffffffffffffffflllllllllllllllllffffffffffffffffffffffffffffffflllllllllllllllllffffffff"},
		{"momentum-reversal", 9890.4000421, 35.45374424, -6.586411016349169, 9, 21, 31, "ffffffffffffffffffffllllllllllllllffffffffffffffffffffffffflllllllllllllllllllllllffffffffffffffffffffffffflllllllllllllllllllllllffffffffffffffffffffffffflllll"},
	}
	bars := referenceBars()
	m := Market{"binance", "BTC/USDT", "15m"}
	cfg := DefaultConfig()
	stop, target := .05, .1
	cfg.StopLoss, cfg.TakeProfit = &stop, &target
	for _, tc := range cases {
		t.Run(tc.strategy, func(t *testing.T) {
			result, err := Backtest(m, bars, tc.strategy, nil, cfg)
			if err != nil {
				t.Fatal(err)
			}
			metrics := result.Metrics
			if metrics.TradeCount != tc.count || metrics.SharpeRatio == nil ||
				math.Abs(metrics.FinalEquity-tc.equity) > 1e-8 || math.Abs(metrics.TotalFees-tc.fee) > 1e-8 ||
				math.Abs(*metrics.SharpeRatio-tc.sharpe) > 1e-9 {
				t.Fatalf("reference metrics differ: %+v", metrics)
			}
			var sequence strings.Builder
			for _, signal := range result.Signals {
				sequence.WriteByte(signal.Side[0])
			}
			if sequence.String() != tc.signals {
				t.Fatalf("reference signals differ: %s", sequence.String())
			}
			first := result.Trades[0]
			if first.EntryTime != bars[tc.firstOpen].Timestamp || first.ExitTime != bars[tc.firstClose].Timestamp || first.ExitReason != "stop-loss" {
				t.Fatalf("reference first trade differs: %+v", first)
			}
		})
	}
}

func TestWalkForwardSelectionUsesTrainingOnly(t *testing.T) {
	bars := referenceBars()
	m := Market{"binance", "BTC/USDT", "15m"}
	in := SweepInput{Parameter: "lookback", From: 5, To: 25, Step: 5, Mode: "walk-forward"}
	baseline, err := Sweep(context.Background(), m, bars, "momentum-reversal", nil, DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i := 128; i < len(bars); i++ {
		bars[i].Open *= 2
		bars[i].High *= 2
		bars[i].Low *= 2
		bars[i].Close *= 2
	}
	changed, err := Sweep(context.Background(), m, bars, "momentum-reversal", nil, DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Final.Value != changed.Final.Value || baseline.Final.Training.FinalEquity != changed.Final.Training.FinalEquity {
		t.Fatal("changes to final test segment influenced training choice")
	}
}

func TestHoldoutTrainingTieIsIndependentOfRequestOrder(t *testing.T) {
	bars := referenceBars()
	m := Market{"binance", "BTC/USDT", "15m"}
	run := func(candidates []Parameters) HoldoutResult {
		t.Helper()
		report, err := EvaluateHoldout(t.Context(), m, bars, intervalMillis, HoldoutInput{
			DatasetID: "fixture", StrategyID: "momentum-reversal", Candidates: candidates, Config: DefaultConfig(), Split: 80,
		})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	a, b := Parameters{"lookback": 20.0, "thresholdPct": 100.0}, Parameters{"lookback": 3.0, "thresholdPct": 100.0}
	got, reversed := run([]Parameters{a, b}), run([]Parameters{b, a})
	if got.Selected != 0 || reversed.Selected != 1 || got.Holdout.Parameters["lookback"] != 20.0 ||
		len(got.Holdout.Signals) != 80 || got.Holdout.Signals[0].Timestamp != bars[80].Timestamp || got.Holdout.Signals[0].Side != Flat {
		t.Fatalf("got unexpected chronological holdout boundaries or tie-break: %d, %d", got.Selected, reversed.Selected)
	}
}
