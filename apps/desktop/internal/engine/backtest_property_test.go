package engine

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

func executionCandle(at int64, open, close float64) Candle {
	return Candle{Timestamp: at, Open: open, High: max(open, close), Low: min(open, close), Close: close, Volume: 1}
}

func executionCandles(start, interval int64, closes []float64) []Candle {
	bars := make([]Candle, len(closes))
	for i, close := range closes {
		bars[i] = executionCandle(start+int64(i)*interval, close, close)
	}
	return bars
}

// The inherited execution regression cases are recorded in docs/functional-architecture.md.
func TestBacktestCloseSignalsExecuteAtNextOpen(t *testing.T) {
	rng := rand.New(rand.NewPCG(294, 4567))
	market := Market{Exchange: "kraken", Symbol: "BTC/USD", Timeframe: "15m"}
	for sample := range 48 {
		lookback := 2 + rng.IntN(10)
		base := float64(32 + rng.IntN(100))
		closes := make([]float64, lookback+3)
		for i := range lookback {
			closes[i] = base
		}
		closes[lookback], closes[lookback+1], closes[lookback+2] = 2*base, base/2, 3*base
		bars := executionCandles(int64(rng.IntN(100_000)), intervalMillis, closes)
		entry, exit := lookback+1, lookback+2
		bars[entry] = executionCandle(bars[entry].Timestamp, 4*base, bars[entry].Close)
		bars[exit] = executionCandle(bars[exit].Timestamp, 2*base, bars[exit].Close)
		cfg := DefaultConfig()
		cfg.SlippageRate = float64(sample%4) / 64
		params := Parameters{"lookback": float64(lookback), "thresholdPct": 25.0}
		got, err := Backtest(market, bars, "momentum-reversal", params, cfg)
		if err != nil {
			t.Fatalf("sample %d: %v", sample, err)
		}

		// The first rise exceeds the threshold, the fall clears it, and the
		// final close asks to go long again when no subsequent open exists.
		wantSignals := make([]Signal, len(bars))
		for i, bar := range bars {
			wantSignals[i] = Signal{Timestamp: bar.Timestamp, Side: Flat}
		}
		wantSignals[lookback].Side, wantSignals[exit].Side = Long, Long
		if !slices.Equal(got.Signals, wantSignals) {
			t.Fatalf("sample %d: signals = %+v, want %+v", sample, got.Signals, wantSignals)
		}
		if len(got.Trades) != 1 {
			t.Fatalf("sample %d: want one completed trade and no terminal reentry, got %+v", sample, got.Trades)
		}
		trade := got.Trades[0]
		if trade.Side != Long || trade.EntryTime != bars[entry].Timestamp || trade.ExitTime != bars[exit].Timestamp ||
			trade.ExitReason != "signal" || trade.EntryPrice != bars[entry].Open*(1+cfg.SlippageRate) ||
			trade.ExitPrice != bars[exit].Open*(1-cfg.SlippageRate) {
			t.Fatalf("sample %d: expected actions at bars %d and %d opens with adverse slippage, got %+v", sample, entry, exit, trade)
		}

		// Change only the final close and the dependent wick. The final signal
		// flips, but the trade has already completed at that bar's open.
		bars[exit] = executionCandle(bars[exit].Timestamp, bars[exit].Open, base/2)
		changed, err := Backtest(market, bars, "momentum-reversal", params, cfg)
		if err != nil {
			t.Fatalf("sample %d: rerun: %v", sample, err)
		}
		wantSignals[exit].Side = Flat
		if !slices.Equal(changed.Signals, wantSignals) || !slices.Equal(changed.Trades, got.Trades) || !slices.Equal(changed.Equity, got.Equity) {
			t.Fatalf("sample %d: close revision changed a completed open action: signals=%+v trades=%+v", sample, changed.Signals, changed.Trades)
		}
	}
}

func TestBacktestAmbiguousProtectionFavorsStop(t *testing.T) {
	rng := rand.New(rand.NewPCG(478, 9031))
	market := Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
	params := Parameters{"lookback": 2.0, "thresholdPct": 25.0}
	for sample := range 32 {
		base := float64(32 + rng.IntN(64))
		cfg := DefaultConfig()
		stopRate, targetRate := float64(1+rng.IntN(3))/8, float64(1+rng.IntN(3))/8
		cfg.StopLoss, cfg.TakeProfit = &stopRate, &targetRate
		cfg.SlippageRate = float64(sample%4) / 64
		entry := 2 * base * (1 + cfg.SlippageRate)
		stop, target := entry*(1-stopRate), entry*(1+targetRate)
		bars := executionCandles(0, intervalMillis, []float64{base, base, 2 * base, 2 * base, entry})
		wick := float64(1 + rng.IntN(8))
		cases := []struct {
			name            string
			open, low, high float64
			reason          string
			trigger         float64
		}{
			{"touch-both-intrabar", entry, stop, target, "stop-loss", stop},
			{"cross-both-intrabar", entry, stop - wick, target + wick, "stop-loss", stop},
			{"target-only-intrabar", entry, entry, target, "take-profit", target},
			{"stop-opening-gap", stop - wick, stop - wick, target, "stop-loss", stop - wick},
			{"target-opening-gap", target + wick, stop, target + wick, "take-profit", target + wick},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				bar := &bars[4]
				bar.Open, bar.Low, bar.High = tc.open, tc.low, tc.high
				got, err := Backtest(market, bars, "momentum-reversal", params, cfg)
				if err != nil {
					t.Fatalf("sample %d: %v", sample, err)
				}
				if len(got.Trades) != 1 {
					t.Fatalf("sample %d: want one protective exit, got %+v", sample, got.Trades)
				}
				trade := got.Trades[0]
				if trade.EntryTime != bars[3].Timestamp || trade.ExitTime != bar.Timestamp || trade.ExitReason != tc.reason ||
					trade.EntryPrice != entry || trade.ExitPrice != tc.trigger*(1-cfg.SlippageRate) {
					t.Fatalf("sample %d: expected %s from trigger %g on %+v, got %+v", sample, tc.reason, tc.trigger, *bar, trade)
				}
			})
		}
	}
}

func FuzzBacktestRejectsInvalidTimestamps(f *testing.F) {
	for kind := range uint8(4) {
		f.Add(kind, uint8(2), uint16(100))
	}
	f.Fuzz(func(t *testing.T, kind, index uint8, seconds uint16) {
		market := Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
		params := Parameters{"lookback": 2.0, "thresholdPct": 25.0}
		bars := executionCandles(1_700_000_000_000, 1000+int64(seconds)*1000, []float64{100, 100, 200, 160})
		if _, err := Backtest(market, bars, "momentum-reversal", params, DefaultConfig()); err != nil {
			t.Fatalf("valid timestamps rejected: %v", err)
		}
		i := 1 + int(index)%(len(bars)-1)
		switch kind % 4 {
		case 0:
			bars[i].Timestamp = bars[i-1].Timestamp
		case 1:
			bars[i].Timestamp = bars[i-1].Timestamp - 1
		case 2:
			bars[i].Timestamp = -1 - int64(seconds)
		case 3:
			bars[i].Timestamp = 1<<53 + int64(seconds)
		}
		if _, err := Backtest(market, bars, "momentum-reversal", params, DefaultConfig()); err == nil {
			t.Fatalf("backtest accepted invalid timestamps: %+v", bars)
		}
	})
}

// 61c0b36 covered distinct winning and losing trades after metric aggregation changed.
func TestBacktestMetricsTrackGeneratedWinsAndLosses(t *testing.T) {
	rng := rand.New(rand.NewPCG(494, 351))
	market := Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
	params := Parameters{"lookback": 2.0, "thresholdPct": 25.0}
	for sample := range 24 {
		base := float64(64 + rng.IntN(128))
		bars := executionCandles(0, intervalMillis, []float64{base, base, 2 * base, base, base, base, 2 * base, base, base})
		winning, losing := 4*base, base/2
		if sample%2 == 1 {
			winning, losing = losing, winning
		}
		bars[4] = executionCandle(bars[4].Timestamp, winning, base)
		bars[8] = executionCandle(bars[8].Timestamp, losing, base)
		cfg := Config{InitialCapital: 10_000, PositionFraction: 0.25, FeeRate: 0.001}
		got, err := Backtest(market, bars, "momentum-reversal", params, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Trades) != 2 {
			t.Fatalf("sample %d: want two trades, got %+v", sample, got.Trades)
		}
		a, b := got.Trades[0], got.Trades[1]
		gain, loss := max(a.NetPnL, b.NetPnL), min(a.NetPnL, b.NetPnL)
		metrics := got.Metrics
		if gain <= 0 || loss >= 0 || metrics.TradeCount != 2 || metrics.WinRate != 0.5 ||
			metrics.ProfitFactor == nil || *metrics.ProfitFactor != gain/-loss ||
			math.Abs(metrics.TotalFees-(a.Fees+b.Fees)) > 1e-9 ||
			math.Abs(metrics.FinalEquity-(cfg.InitialCapital+gain+loss)) > 1e-8 {
			t.Fatalf("sample %d: metrics %+v disagree with trades %+v", sample, metrics, got.Trades)
		}
	}
}
