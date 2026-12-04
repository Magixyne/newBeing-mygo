package engine

import (
	"slices"
	"testing"
	"time"
)

func FuzzAlphaDailyPrefixIgnoresFutureEvidence(f *testing.F) {
	f.Add(int16(123), uint8(15), uint8(3))
	f.Add(int16(-30000), uint8(49), uint8(25))
	f.Add(int16(0), uint8(0), uint8(0))
	f.Fuzz(func(t *testing.T, signal int16, capPercent, feeBPS uint8) {
		data := makeAlphaSimulationFixture()
		prefix := data
		prefix.Sessions = prefix.Sessions[:3]
		cap := float64(1+capPercent%50) / 100
		in := AlphaInput{Expression: "ts_max(signal, 2) - ts_min(signal, 2)", Settings: AlphaSettings{
			BookSize: 1_000, Truncation: &cap, FeeRate: float64(feeBPS%80) / 10_000,
		}}
		want, err := SimulateAlpha(t.Context(), prefix, in)
		if err != nil {
			t.Fatal(err)
		}

		// The last revealed close and a name listed only later cannot affect earlier opens.
		close := data.Sessions[2].Assets["A"]
		close.Values["signal"] = new(float64(signal))
		data.Sessions[3].Assets["FUTURE"] = AlphaObservation{
			Open: new(10.0), AvailableAt: data.Sessions[3].CloseAt,
			Values: map[string]*float64{"signal": new(-float64(signal))},
		}
		longer, err := SimulateAlpha(t.Context(), data, in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(want.Daily, longer.Daily[:len(want.Daily)]) {
			t.Fatalf("future evidence changed the revealed PnL: before=%+v, after=%+v", want.Daily, longer.Daily)
		}
		for _, day := range longer.Daily {
			if day.MaxWeight > cap {
				t.Fatalf("%s: asset weight %g exceeds cap %g", day.Date, day.MaxWeight, cap)
			}
		}
	})
}

func FuzzAlphaLateFeaturesStayMissing(f *testing.F) {
	f.Add(int16(-300), uint16(1))
	f.Add(int16(20000), uint16(100))
	f.Fuzz(func(t *testing.T, signal int16, delay uint16) {
		data := makeAlphaSimulationFixture()
		row := &data.Sessions[0]
		obs := row.Assets["A"]
		obs.AvailableAt = row.CloseAt.Add(time.Duration(1+int(delay)) * time.Nanosecond)
		row.Assets["A"] = obs
		in := AlphaInput{Expression: "signal", Settings: AlphaSettings{Truncation: new(1.0), Neutralization: "NONE"}}
		want, err := SimulateAlpha(t.Context(), data, in)
		if err != nil {
			t.Fatal(err)
		}
		obs.Values["signal"] = new(float64(signal))
		got, err := SimulateAlpha(t.Context(), data, in)
		if err != nil || !slices.Equal(want.Daily, got.Daily) || !slices.Equal(want.LastPositions, got.LastPositions) {
			t.Fatalf("late evidence changed a run: want %+v, got %+v, err=%v", want.Daily, got.Daily, err)
		}
	})
}

func TestAlphaCapCanLeaveNetExposure(t *testing.T) {
	grid := alphaGrid{assets: []string{"A", "B", "C"}, members: []bool{true, true, true}}
	settings := AlphaSettings{Neutralization: "MARKET", Truncation: new(0.30)}
	weights := make([]float64, 3)
	if err := alphaWeights(t.Context(), 0, []float64{2, -1, -1}, grid, nil, nil, weights, settings); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(weights, []float64{0.30, -0.25, -0.25}) {
		t.Fatalf("hard cap did not leave the clipped exposure unallocated: %v", weights)
	}
}
