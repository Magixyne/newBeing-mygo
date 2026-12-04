package engine

import (
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
)

// The walk-forward selection and rerun fixes share the split rules from 9a703ba and 62e5ce2.
func TestWalkForwardFinalSuffixCannotAffectSelection(t *testing.T) {
	rng := rand.New(rand.NewPCG(299, 1367))
	m := Market{Exchange: "kraken", Symbol: "BTC/USD", Timeframe: "15m"}
	const start int64 = 1_760_500_000_000
	for sample := range 24 {
		lookback := 2 + rng.IntN(8)
		base := float64(32 + rng.IntN(64))
		cfg := Config{InitialCapital: 2048, PositionFraction: 0.5}
		input := SweepInput{Mode: "walk-forward", Parameter: "thresholdPct", From: 25, To: 250, Step: 225}
		trainingProfitable := sample%2 == 0
		train := holdoutPropertySegment(start, 77, base, trainingProfitable)
		trainWinner := input.From
		if !trainingProfitable {
			trainWinner = input.To
		}
		params := Parameters{"lookback": float64(lookback)}
		var previous SweepResult
		for _, profitable := range []bool{true, false} {
			suffix := holdoutPropertySegment(start+int64(len(train))*intervalMillis, 17, base, profitable)
			series := append(train, suffix...)
			got, err := Sweep(t.Context(), m, series, "momentum-reversal", params, cfg, input)
			if err != nil {
				t.Fatalf("sample %d: %v", sample, err)
			}
			if len(got.Validation) != 3 || got.Final == nil {
				t.Fatalf("sample %d: missing walk-forward folds: %+v", sample, got)
			}
			for i, n := range []int{50, 60, 70} {
				fold := got.Validation[i]
				if fold.TrainEnd != n || fold.TestEnd != n+10 || fold.Value != input.From || fold.Training.TotalReturn != 0 {
					t.Fatalf("sample %d: tie did not pick the lowest value in fold %d: %+v", sample, i, fold)
				}
			}
			if got.Final.TrainEnd != 80 || got.Final.TestEnd != 100 || got.Final.Value != trainWinner {
				t.Fatalf("sample %d: want final split 80/100 and threshold %g, got %+v", sample, trainWinner, got.Final)
			}
			selected := Parameters{"lookback": float64(lookback), "thresholdPct": trainWinner}
			standalone, err := Backtest(m, suffix, "momentum-reversal", selected, cfg)
			if err != nil || !reflect.DeepEqual(standalone.Metrics, got.Final.Holdout) {
				t.Fatalf("sample %d: final holdout did not start fresh: got %+v, want %+v, err=%v", sample, got.Final.Holdout, standalone.Metrics, err)
			}
			if !profitable && (!reflect.DeepEqual(got.Validation, previous.Validation) || !reflect.DeepEqual(got.Final.Training, previous.Final.Training)) {
				t.Fatalf("sample %d: final test data changed training or validation", sample)
			}
			previous = got
		}
	}
}

func TestSweepCandidatesFollowExactDecimalGrid(t *testing.T) {
	rng := rand.New(rand.NewPCG(326, 80))
	const key = "thresholdPct"
	params := Parameters{"lookback": 10.0, key: 0.0}
	for sample := range 48 {
		from, step, count := rng.IntN(250), 1+rng.IntN(41), 2+rng.IntN(99)
		to := from + step*(count-1)
		in := SweepInput{Parameter: key, From: float64(from) / 100, To: float64(to) / 100, Step: float64(step) / 100}
		got, err := SweepCandidates(params, in)
		if err != nil || len(got) != count {
			t.Fatalf("sample %d: got %d values, want %d, err=%v", sample, len(got), count, err)
		}
		for i, p := range got {
			want := float64(from+step*i) / 100
			if p.number(key) != want || p.number("lookback") != 10 {
				t.Fatalf("sample %d step %d: %v, want matched inputs and threshold %g", sample, i, p, want)
			}
		}
		got[0]["lookback"] = 5.0
		if got[1].number("lookback") != 10 || params.number("lookback") != 10 {
			t.Fatalf("sample %d: one trial changed research parameters for another", sample)
		}
	}
	if _, err := SweepCandidates(params, SweepInput{Parameter: key, From: 1e20, To: math.Nextafter(1e20, math.Inf(1)), Step: 0.001}); err == nil {
		t.Fatal("accepted duplicate float candidates from a grid finer than its output precision")
	}
}
