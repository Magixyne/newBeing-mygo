package engine

import (
	"fmt"
	"math"
	"testing"
)

func FuzzAlphaExtremaMatchesScan(f *testing.F) {
	f.Add([]byte{0, 1, 6, 7, 4, 8, 9, 1, 0, 2, 10, 11, 12, 3, 5, 6}, uint8(1), uint16(2))
	f.Add([]byte{6, 7, 8, 9, 10, 11, 12, 11, 10, 9, 8, 7, 6}, uint8(0), uint16(3))
	f.Add([]byte{0, 0, 1, 1, 0, 1, 0, 1, 0, 0}, uint8(0), uint16(1))
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6}, uint8(0), uint16(0))
	f.Add([]byte{6, 6, 6, 6}, uint8(0), uint16(4))
	f.Fuzz(func(t *testing.T, raw []byte, columns uint8, width uint16) {
		cols := int(columns)%8 + 1
		rows := min(len(raw)/cols, 256)
		if rows == 0 {
			return
		}
		window := int(width)%(rows+2) + 1
		values := make([]float64, rows*cols)
		for i, v := range raw[:len(values)] {
			switch v {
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
				values[i] = math.MaxFloat64
			default:
				values[i] = float64(int8(v))
			}
		}
		in := expressionTestPanel(rows, cols, map[string][]float64{"x": values})
		for _, op := range []string{"ts_min", "ts_max"} {
			expr := fmt.Sprintf("%s(x, %d)", op, window)
			got, err := evaluateAlphaExpression(t.Context(), expr, in)
			if err != nil {
				t.Fatal(err)
			}
			for i, actual := range got {
				want := math.NaN()
				if i/cols+1 >= window {
					want = values[i]
					for j := i - (window-1)*cols; j <= i; j += cols {
						v := values[j]
						if math.IsNaN(v) || math.IsInf(v, 0) {
							want = math.NaN()
							break
						}
						if op == "ts_min" {
							want = min(want, v)
						} else {
							want = max(want, v)
						}
					}
				}
				if !(math.IsNaN(want) && math.IsNaN(actual)) && math.Float64bits(want) != math.Float64bits(actual) {
					t.Fatalf("%s row %d column %d: got %g, want %g", expr, i/cols, i%cols, actual, want)
				}
			}
		}
	})
}
