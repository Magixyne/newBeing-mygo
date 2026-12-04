package engine

import (
	"fmt"
	"math"
	"testing"
)

func referenceAlphaRank(values []float64, cols, window, cell int) float64 {
	if cell/cols+1 < window {
		return math.NaN()
	}
	current := values[cell]
	less, ties := 0, 0
	for i := cell - (window-1)*cols; i <= cell; i += cols {
		v := values[i]
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return math.NaN()
		}
		if v < current {
			less++
		}
		if v == current {
			ties++
		}
	}
	return (float64(less) + float64(ties+1)/2) / float64(window)
}

func requireAlphaRank(t *testing.T, values, got []float64, cols, window int) {
	t.Helper()
	if len(got) != len(values) {
		t.Fatalf("got %d ranks for %d cells", len(got), len(values))
	}
	for cell, actual := range got {
		want := referenceAlphaRank(values, cols, window, cell)
		if math.Float64bits(want) != math.Float64bits(actual) && !(math.IsNaN(want) && math.IsNaN(actual)) {
			t.Fatalf("window %d, row %d, asset %d: rank = %g, want %g", window, cell/cols, cell%cols, actual, want)
		}
	}
}

func FuzzAlphaRollingRankMatchesScan(f *testing.F) {
	f.Add([]byte{0, 1, 0, 1, 6, 1, 1, 2, 10, 5, 4, 0, 0, 0, 1, 7, 6, 4, 10, 1}, uint8(1), uint8(2))
	f.Add([]byte{9, 8, 7, 6, 5, 6, 7, 8, 9, 8, 7, 6, 7, 8, 8}, uint8(0), uint8(4))
	f.Add([]byte{4, 2, 3, 9, 3, 3, 4, 1, 0}, uint8(0), uint8(0))
	f.Fuzz(func(t *testing.T, raw []byte, width, span uint8) {
		cols := int(width)%5 + 1
		rows := min(128, len(raw)/cols)
		if rows == 0 {
			return
		}
		window := 1 + int(span)%rows
		values := make([]float64, rows*cols)
		for i, b := range raw[:len(values)] {
			switch b {
			case 0:
				values[i] = math.Copysign(0, -1)
			case 1:
				values[i] = 0
			case 2:
				values[i] = math.NaN()
			case 3:
				values[i] = math.Inf(1)
			case 4:
				values[i] = math.Inf(-1)
			case 5:
				values[i] = math.SmallestNonzeroFloat64
			default:
				values[i] = float64(int8(b))
			}
		}
		got := make([]float64, len(values))
		if err := alphaRollingRank(t.Context(), cols, window, values, got); err != nil {
			t.Fatal(err)
		}
		requireAlphaRank(t, values, got, cols, window)
		in := expressionTestPanel(rows, cols, map[string][]float64{"x": values})
		got, err := evaluateAlphaExpression(t.Context(), fmt.Sprintf("ts_rank(x, %d)", window), in)
		if err != nil {
			t.Fatal(err)
		}
		requireAlphaRank(t, values, got, cols, window)
	})
}

func TestAlphaRankLongPanelAndCausalPrefix(t *testing.T) {
	const rows, cols, window = 512, 3, 160
	values := make([]float64, rows*cols)
	for row := range rows {
		values[row*cols] = math.Float64frombits(math.Float64bits(1) + uint64((row*317)%97))
		if row%2 == 0 {
			values[row*cols+1] = math.Copysign(0, -1)
		}
		values[row*cols+2] = float64(row)
	}
	values[181*cols] = math.NaN()
	values[211*cols+2] = math.Inf(-1)
	const expression = "ts_rank(x, 160)"
	full, err := evaluateAlphaExpression(t.Context(), expression, expressionTestPanel(rows, cols, map[string][]float64{"x": values}))
	if err != nil {
		t.Fatal(err)
	}
	requireAlphaRank(t, values, full, cols, window)
	for _, prefix := range []int{window, 256, 490} {
		prefixValues := values[:prefix*cols]
		got, err := evaluateAlphaExpression(t.Context(), expression, expressionTestPanel(prefix, cols, map[string][]float64{"x": prefixValues}))
		if err != nil {
			t.Fatal(err)
		}
		for cell, actual := range got {
			if math.Float64bits(full[cell]) != math.Float64bits(actual) && !(math.IsNaN(full[cell]) && math.IsNaN(actual)) {
				t.Fatalf("suffix changed rank in prefix of %d rows at cell %d: %g to %g", prefix, cell, actual, full[cell])
			}
		}
	}
}
