package engine

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

// In each segment the low threshold signals long on the first rise. The high
// threshold cannot enter before the segment ends. The later opens determine
// whether the low threshold beats or loses to the idle candidate.
func holdoutPropertySegment(start int64, warmup int, base float64, profitable bool) []Candle {
	closes := make([]float64, warmup+3)
	for i := range warmup {
		closes[i] = base
	}
	closes[warmup] = 2 * base
	if profitable {
		closes[warmup+1], closes[warmup+2] = 3*base, 4*base
	} else {
		closes[warmup+1], closes[warmup+2] = base/2, base/2
	}
	bars := executionCandles(start, intervalMillis, closes)
	entryOpen, exitOpen := 2*base, 3*base
	if !profitable {
		entryOpen, exitOpen = 4*base, base/4
	}
	bars[warmup+1] = executionCandle(bars[warmup+1].Timestamp, entryOpen, closes[warmup+1])
	bars[warmup+2] = executionCandle(bars[warmup+2].Timestamp, exitOpen, closes[warmup+2])
	return bars
}

// docs/research-evaluations.md records the inherited holdout-only perturbation case.
func TestHoldoutSelectionAndTrainingIgnoreHoldoutCandles(t *testing.T) {
	rng := rand.New(rand.NewPCG(543, 8539))
	market := Market{Exchange: "kraken", Symbol: "BTC/USD", Timeframe: "15m"}
	const start = 1_760_000_000_000
	for sample := range 36 {
		lookback := 2 + rng.IntN(7)
		low := Parameters{"lookback": float64(lookback), "thresholdPct": 25.0}
		high := Parameters{"lookback": float64(lookback), "thresholdPct": 250.0}
		candidates := []Parameters{low, high}
		lowIndex := rng.IntN(2)
		candidates[0], candidates[lowIndex] = candidates[lowIndex], candidates[0]
		config := Config{InitialCapital: 2048, PositionFraction: 0.5}
		trainingProfitable := sample%2 == 0
		train := holdoutPropertySegment(start, lookback+rng.IntN(5), float64(32+rng.IntN(128)), trainingProfitable)
		wantWinner := lowIndex
		if !trainingProfitable {
			wantWinner = 1 - lowIndex
		}
		splitAt := start + int64(len(train))*intervalMillis
		warmup, base := lookback+rng.IntN(5), float64(32+rng.IntN(128))
		input := HoldoutInput{DatasetID: "fixture", StrategyID: "momentum-reversal", Candidates: candidates, Config: config, Split: len(train)}

		standalone := func(bars []Candle) []Result {
			t.Helper()
			results := make([]Result, len(candidates))
			for i, params := range candidates {
				result, err := Backtest(market, bars, input.StrategyID, params, config)
				if err != nil {
					t.Fatalf("sample %d: standalone candidate %d: %v", sample, i, err)
				}
				results[i] = result
			}
			return results
		}
		wantTraining := standalone(train)
		if wantTraining[wantWinner].Metrics.TotalReturn <= wantTraining[1-wantWinner].Metrics.TotalReturn {
			t.Fatalf("sample %d: training fixture did not produce a strict winner", sample)
		}
		for _, profitable := range []bool{true, false} {
			suffix := holdoutPropertySegment(splitAt, warmup, base, profitable)
			wantHoldout := standalone(suffix)
			ret := wantHoldout[lowIndex].Metrics.TotalReturn
			if wantHoldout[1-lowIndex].Metrics.TotalReturn != 0 || profitable && ret <= 0 || !profitable && ret >= 0 {
				t.Fatalf("sample %d: holdout fixture did not flip the standalone ranking, profitable=%v", sample, profitable)
			}
			got, err := EvaluateHoldout(t.Context(), market, append(train, suffix...), intervalMillis, input)
			if err != nil {
				t.Fatalf("sample %d: profitable=%v: %v", sample, profitable, err)
			}
			if got.Selected != wantWinner || !reflect.DeepEqual(got.Training, wantTraining) {
				t.Fatalf("sample %d: profitable=%v changed training or selection: selected %d, want %d", sample, profitable, got.Selected, wantWinner)
			}
			if !reflect.DeepEqual(got.Holdout, wantHoldout[wantWinner]) {
				t.Fatalf("sample %d: profitable=%v: selected strategy did not start fresh on holdout", sample, profitable)
			}
			wantTrain := Boundary{Start: 0, End: len(train), StartAt: start, EndAt: splitAt}
			wantTest := Boundary{Start: len(train), End: len(train) + len(suffix), StartAt: splitAt, EndAt: splitAt + int64(len(suffix))*intervalMillis}
			if got.Train != wantTrain || got.Test != wantTest {
				t.Fatalf("sample %d: wrong half-open boundaries: train=%+v holdout=%+v", sample, got.Train, got.Test)
			}
		}
	}
}
