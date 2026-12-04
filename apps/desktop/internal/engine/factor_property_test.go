package engine

import (
	"fmt"
	"math"
	"testing"
)

func referenceFactorWindow(op string, values []float64, i, n int) float64 {
	switch op {
	case "ts_delay", "ts_delta":
		if i < n {
			return math.NaN()
		}
		if op == "ts_delay" {
			return values[i-n]
		}
		return values[i] - values[i-n]
	}
	if i+1 < n {
		return math.NaN()
	}
	window := values[i+1-n : i+1]
	var sum float64
	lo, hi := math.Inf(1), math.Inf(-1)
	less, ties := 0, 0
	for _, v := range window {
		if !Finite(v) {
			return math.NaN()
		}
		sum += v
		lo, hi = min(lo, v), max(hi, v)
		if v < values[i] {
			less++
		} else if v == values[i] {
			ties++
		}
	}
	switch op {
	case "ts_sum":
		return sum
	case "ts_mean":
		return sum / float64(n)
	case "ts_min":
		return lo
	case "ts_max":
		return hi
	case "ts_rank":
		return (float64(less) + float64(ties+1)/2) / float64(n)
	case "ts_std_dev":
		mean := sum / float64(n)
		var variance float64
		for _, v := range window {
			variance += (v - mean) * (v - mean)
		}
		return math.Sqrt(variance / float64(n))
	}
	panic(op)
}

func FuzzFactorWindowMatchesReference(f *testing.F) {
	f.Add([]byte{0, 1, 0, 1, 2, 8, 9, 10, 5, 6, 7}, uint8(1))
	f.Add([]byte{6, 6, 0, 5, 5, 1, 7, 8}, uint8(3))
	f.Add([]byte{}, uint8(0))
	f.Add([]byte{0, 0, 1}, uint8(9))
	f.Fuzz(func(t *testing.T, raw []byte, width uint8) {
		values := make([]float64, min(len(raw), 128))
		bars := make([]Candle, len(values))
		special := []float64{math.Copysign(0, -1), 0, math.NaN(), math.Inf(1), math.Inf(-1), math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64}
		for i, b := range raw[:len(values)] {
			v := float64(int8(b))
			if int(b) < len(special) {
				v = special[b]
			}
			bars[i].Close, values[i] = v, v
		}
		window := 1 + int(width)
		for _, op := range []string{"ts_delay", "ts_delta", "ts_sum", "ts_mean", "ts_min", "ts_max", "ts_rank", "ts_std_dev"} {
			expr := fmt.Sprintf("v = %s(close, %d); v", op, window)
			got := EvaluateFactor(expr, bars)
			if !got.OK || len(got.Values) != len(values) {
				t.Fatalf("%s: %d values, diagnostics %+v", expr, len(got.Values), got.Errors)
			}
			for i, actual := range got.Values {
				want := referenceFactorWindow(op, values, i, window)
				if Finite(want) {
					if actual == nil || math.Float64bits(*actual) != math.Float64bits(want) {
						t.Fatalf("%s at bar %d: got %v, want %g", expr, i, actual, want)
					}
				} else if actual != nil {
					t.Fatalf("%s at bar %d: got %g for missing result", expr, i, *actual)
				}
			}
		}
	})
}

func TestLegacyFactorPointMissingSemantics(t *testing.T) {
	values := []float64{math.Copysign(0, -1), 0, -2, 3, math.MaxFloat64, math.NaN(), math.Inf(-1), math.Inf(1)}
	var bars []Candle
	for _, a := range values {
		for _, b := range values {
			bars = append(bars, Candle{Open: b, Close: a})
		}
	}
	for _, expression := range []string{"close && open", "close || open", "close ? open : -close", "close + open", "close / open"} {
		got := EvaluateFactor(expression, bars)
		if !got.OK || len(got.Values) != len(bars) {
			t.Fatalf("%s: invalid result: %+v", expression, got.Errors)
		}
		for i, bar := range bars {
			a, b := bar.Close, bar.Open
			want := math.NaN()
			if Finite(a) {
				switch expression {
				case "close && open":
					switch {
					case a == 0:
						want = 0
					case Finite(b) && b == 0:
						want = 0
					case Finite(b):
						want = 1
					}
				case "close || open":
					switch {
					case a != 0:
						want = 1
					case Finite(b) && b != 0:
						want = 1
					case Finite(b):
						want = 0
					}
				case "close ? open : -close":
					want = -a
					if a != 0 {
						want = b
					}
				case "close + open":
					want = a + b
				case "close / open":
					if Finite(b) {
						want = a / b
					}
				}
			}
			actual := got.Values[i]
			if Finite(want) {
				if actual == nil || math.Float64bits(*actual) != math.Float64bits(want) {
					t.Fatalf("%s with close %g and open %g: want %g", expression, a, b, want)
				}
			} else if actual != nil {
				t.Fatalf("%s with close %g and open %g: expected missing, got %g", expression, a, b, *actual)
			}
		}
	}
}
