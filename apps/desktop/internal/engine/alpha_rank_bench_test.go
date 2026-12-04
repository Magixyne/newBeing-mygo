package engine

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

func alphaRankFixture(rows, cols int) []float64 {
	rng := rand.New(rand.NewPCG(526, 819))
	signal := make([]float64, rows*cols)
	for i := range signal {
		signal[i] = rng.Float64()
	}
	return signal
}

func BenchmarkAlphaTimeRank(b *testing.B) {
	for _, shape := range [][3]int{{252, 32, 20}, {5000, 16, 2500}} {
		rows, cols, window := shape[0], shape[1], shape[2]
		b.Run(fmt.Sprintf("%dx%d/w%d", rows, cols, window), func(b *testing.B) {
			in := expressionTestPanel(rows, cols, map[string][]float64{"x": alphaRankFixture(rows, cols)})
			expr := fmt.Sprintf("ts_rank(x, %d)", window)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := evaluateAlphaExpression(b.Context(), expr, in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkAlphaRankSimulation(b *testing.B) {
	const rows, cols = 5000, 16
	signal := alphaRankFixture(rows, cols)
	data := AlphaDataset{Name: "Rank benchmark", Source: "synthetic benchmark", Currency: "USD", Sessions: make([]AlphaSession, rows)}
	day := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	assets := make([]string, cols)
	for col := range assets {
		assets[col] = fmt.Sprintf("S%02d", col)
	}
	for row := range data.Sessions {
		openAt, closeAt := day.Add(14*time.Hour), day.Add(21*time.Hour)
		session := AlphaSession{Date: day.Format(time.DateOnly), OpenAt: openAt, CloseAt: closeAt, Assets: make(map[string]AlphaObservation, cols)}
		for col, id := range assets {
			x := signal[row*cols+col]
			session.Assets[id] = AlphaObservation{Open: new(50 + x), AvailableAt: closeAt, Values: map[string]*float64{"signal": new(x)}}
		}
		data.Sessions[row] = session
		day = day.AddDate(0, 0, 1)
	}
	in := AlphaInput{Expression: "ts_rank(signal, 2500) - 0.5"}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := SimulateAlpha(b.Context(), data, in); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFactorRollingMinimum(b *testing.B) {
	const rows = 4000
	bars := make([]Candle, rows)
	for i, x := range alphaRankFixture(rows, 1) {
		bars[i].Close = x
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := EvaluateFactor("ts_min(close, 2000)", bars); !got.OK {
			b.Fatalf("factor failed: %+v", got.Errors)
		}
	}
}
