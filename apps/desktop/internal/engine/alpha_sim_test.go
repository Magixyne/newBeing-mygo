package engine

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func makeAlphaSimulationFixture() AlphaDataset {
	data := AlphaDataset{Name: "Next-open fixture", Currency: "USD", Source: "test"}
	dates := []string{"2024-01-02", "2024-01-03", "2024-01-04", "2024-01-05"}
	opens := [][2]float64{{100, 100}, {10, 20}, {12, 18}, {1, 1000}}
	signals := [][2]float64{{3, 1}, {-3, 3}, {99, -99}, {1000, -1000}}
	for i, date := range dates {
		day, _ := time.Parse(time.DateOnly, date)
		openAt, closeAt := day.Add(14*time.Hour), day.Add(21*time.Hour)
		session := AlphaSession{Date: date, OpenAt: openAt, CloseAt: closeAt, Assets: make(map[string]AlphaObservation)}
		for j, id := range []string{"A", "B"} {
			session.Assets[id] = AlphaObservation{
				Open:        new(opens[i][j]),
				AvailableAt: closeAt,
				Values:      map[string]*float64{"signal": new(signals[i][j])},
			}
		}
		data.Sessions = append(data.Sessions, session)
	}
	return data
}

func checkAlphaNear(t *testing.T, name string, got, want float64) {
	t.Helper()
	if !Finite(got) || math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %.12g, want %.12g", name, got, want)
	}
}

func TestSimulateAlphaNextOpenHardCap(t *testing.T) {
	data := makeAlphaSimulationFixture()
	input := AlphaInput{Expression: "signal", Settings: AlphaSettings{
		StartDate: "2024-01-03", EndDate: "2024-01-04", BookSize: 1000, Truncation: new(0.10), FeeRate: 0.01,
	}}
	run, err := SimulateAlpha(t.Context(), data, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Daily) != 2 || run.Daily[0].Date != input.Settings.StartDate || run.Daily[1].Date != input.Settings.EndDate {
		t.Fatalf("unexpected execution range: %+v", run.Daily)
	}
	for i, day := range run.Daily {
		if day.Long != 1 || day.Short != 1 || day.MaxWeight != 0.10 {
			t.Fatalf("day %d exceeded the hard cap or lost a side: %+v", i, day)
		}
	}
	checkAlphaNear(t, "initial turnover dollars", run.Daily[0].Traded, 200)
	checkAlphaNear(t, "first-open fee", run.Daily[0].PnL, -2)
	checkAlphaNear(t, "second-open rebalance dollars", run.Daily[1].Traded, 410)
	checkAlphaNear(t, "open-to-open PnL after fee", run.Daily[1].PnL, 25.9)
	checkAlphaNear(t, "average daily turnover", run.Metrics.Turnover, 0.305)
	checkAlphaNear(t, "drawdown", run.Metrics.Drawdown, 0.004)
	if len(run.LastPositions) != 2 || run.LastPositions[0].Asset != "A" || run.LastPositions[0].Weight != -0.10 || run.LastPositions[1].Asset != "B" || run.LastPositions[1].Weight != 0.10 {
		t.Fatalf("unexpected last positions: %+v", run.LastPositions)
	}
	if len(run.Yearly) != 1 || run.Yearly[0].Year != 2024 || run.Yearly[0].Metrics.Sessions != 2 {
		t.Fatalf("unexpected annual breakdown: %+v", run.Yearly)
	}

	future := data.Sessions[3].Assets["A"]
	future.Values["future_only"] = new(1.0)
	input.Expression = "future_only"
	if _, err := SimulateAlpha(t.Context(), data, input); err == nil || !strings.Contains(err.Error(), "future_only") {
		t.Fatalf("expression read a field after the end date: %v", err)
	}
}

func TestSimulateAlphaPITAndMissingOpeningPrice(t *testing.T) {
	data := makeAlphaSimulationFixture()
	late := data.Sessions[0].Assets["A"]
	late.AvailableAt = data.Sessions[0].CloseAt.Add(time.Minute)
	data.Sessions[0].Assets["A"] = late
	missing := data.Sessions[1].Assets["A"]
	missing.Open = nil
	data.Sessions[1].Assets["A"] = missing
	input := AlphaInput{Expression: "signal", Settings: AlphaSettings{
		StartDate: "2024-01-03", EndDate: "2024-01-03", Neutralization: "NONE", BookSize: 100, Truncation: new(1.0),
	}}
	run, err := SimulateAlpha(t.Context(), data, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.LastPositions) != 1 || run.LastPositions[0].Asset != "B" || run.LastPositions[0].Quantity != 5 {
		t.Fatalf("late signal contributed to holdings: %+v", run.LastPositions)
	}
	if run.Metrics.Sharpe != nil || run.Metrics.Fitness != nil {
		t.Fatalf("sample statistics for a single session: %+v", run.Metrics)
	}

	data.Sessions[1].Assets["A"].Values["signal"] = nil
	data.Sessions[1].Assets["B"].Values["signal"] = nil
	held := data.Sessions[2].Assets["B"]
	held.Open = nil
	data.Sessions[2].Assets["B"] = held
	input.Settings.EndDate = "2024-01-04"
	if _, err := SimulateAlpha(t.Context(), data, input); err == nil || !strings.Contains(err.Error(), `2024-01-04 "B"`) {
		t.Fatalf("missing mark and liquidation open: %v", err)
	}
	late.AvailableAt = data.Sessions[0].CloseAt
	data.Sessions[0].Assets["A"] = late
	if _, err := SimulateAlpha(t.Context(), data, input); err == nil || !strings.Contains(err.Error(), `2024-01-03 "A"`) {
		t.Fatalf("missing initial fill: %v", err)
	}
	input.Settings.Neutralization = "SECTOR"
	if _, err := SimulateAlpha(t.Context(), data, input); err == nil || !strings.Contains(err.Error(), "group labels") {
		t.Fatalf("missing sector classification: %v", err)
	}
}

func TestSimulateAlphaColumnDiscoveryUsesFrozenPrefix(t *testing.T) {
	data := makeAlphaSimulationFixture()
	future := data.Sessions[2].Assets["A"]
	future.Groups = map[string]string{"industry": "X"}
	data.Sessions[2].Assets["A"] = future
	in := AlphaInput{Expression: "group_rank(signal, industry)", Settings: AlphaSettings{
		EndDate: data.Sessions[1].Date, Neutralization: "NONE",
	}}
	if _, err := SimulateAlpha(t.Context(), data, in); err == nil || !strings.Contains(err.Error(), "Unknown group column: industry") {
		t.Fatalf("group recorded after the end date became visible: %v", err)
	}

	last := data.Sessions[1].Assets["A"]
	last.Groups = map[string]string{"industry": "X"}
	last.Values["late_signal"] = new(5.0)
	last.AvailableAt = data.Sessions[1].CloseAt.Add(time.Minute)
	data.Sessions[1].Assets["A"] = last
	in.Expression = "group_rank(late_signal, industry)"
	in.Settings.EndDate = data.Sessions[2].Date
	run, err := SimulateAlpha(t.Context(), data, in)
	if err != nil || len(run.LastPositions) != 0 {
		t.Fatalf("known but late columns affected the next open: positions=%+v, error=%v", run.LastPositions, err)
	}

	last.AvailableAt = data.Sessions[1].CloseAt
	data.Sessions[1].Assets["A"] = last
	run, err = SimulateAlpha(t.Context(), data, in)
	if err != nil || len(run.LastPositions) != 1 || run.LastPositions[0].Asset != "A" {
		t.Fatalf("on-time signal did not reach the next open: positions=%+v, error=%v", run.LastPositions, err)
	}
}

func TestValidateAlphaDatasetUniverseLabel(t *testing.T) {
	data := makeAlphaSimulationFixture()
	for _, label := range []string{"A", "A0_", "A" + strings.Repeat("1", 23)} {
		obs := data.Sessions[0].Assets["A"]
		obs.Universes = []string{label}
		data.Sessions[0].Assets["A"] = obs
		if err := ValidateAlphaDataset(data); err != nil {
			t.Errorf("valid membership %q rejected: %v", label, err)
		}
	}
	for _, label := range []string{"", "ALL", "a", "_A", "1A", "Aé", "A\n", "A" + strings.Repeat("1", 24)} {
		obs := data.Sessions[0].Assets["A"]
		obs.Universes = []string{label}
		data.Sessions[0].Assets["A"] = obs
		if err := ValidateAlphaDataset(data); err == nil || !strings.Contains(err.Error(), "invalid universe membership") {
			t.Errorf("invalid membership %q: %v", label, err)
		}
	}
}

func TestScreenAlphaRequiresBothSubUniverses(t *testing.T) {
	run := AlphaRun{
		Input: AlphaInput{Settings: AlphaSettings{Universe: "TOP3000"}},
		Daily: []AlphaDay{
			{Date: "2022-01-01", PnL: -1}, {Date: "2022-12-31", PnL: -1},
			{Date: "2023-01-01", PnL: 1}, {Date: "2023-12-31", PnL: 1.76},
		},
		Metrics: AlphaMetrics{Fitness: new(2.0), Turnover: 0.25, MaxWeight: 0.08},
	}
	run.Metrics.Sharpe = alphaSharpe(run.Daily)
	subs := map[string]AlphaRun{"TOP1000": {Metrics: AlphaMetrics{Sharpe: new(1.0)}}}
	if screen := ScreenAlpha(run, subs); screen.LocalPass {
		t.Fatalf("passed without TOP500: %+v", screen)
	}
	subs["TOP500"] = AlphaRun{Metrics: AlphaMetrics{Sharpe: new(0.7)}}
	if screen := ScreenAlpha(run, subs); !screen.LocalPass {
		t.Fatalf("low-turnover ladder did not pass: %+v", screen)
	}
	run.Metrics.Turnover = 0.30
	if check := alphaISLadder(run); check.Status != alphaUnavailable {
		t.Fatalf("the unreduced ladder should require a third year: %+v", check)
	}
}

func TestAlphaCorrelationUsesSharedDates(t *testing.T) {
	candidate := AlphaRun{ID: "candidate", Currency: "USD", EngineVersion: AlphaVersion, Metrics: AlphaMetrics{Sharpe: new(2.2)}}
	start, _ := time.Parse(time.DateOnly, "2024-01-02")
	for i := range 250 {
		candidate.Daily = append(candidate.Daily, AlphaDay{Date: start.AddDate(0, 0, i).Format(time.DateOnly), PnL: float64(i % 7)})
	}
	z, a, shorter, constant, improves := candidate, candidate, candidate, candidate, candidate
	z.ID, a.ID, shorter.ID, constant.ID, improves.ID = "z", "a", "short", "constant", "improves"
	shorter.Daily = shorter.Daily[:249]
	constant.Daily = slices.Clone(constant.Daily)
	for i := range constant.Daily {
		constant.Daily[i].PnL = 7
	}
	improves.Metrics.Sharpe = new(2.0)
	otherCurrency := candidate
	otherCurrency.ID, otherCurrency.Currency = "foreign", "EUR"
	result := AlphaSelfCorrelation(candidate, []AlphaRun{z, a, shorter, constant, improves, otherCurrency})
	if result.Compared != 3 || result.Unavailable != 3 || !slices.Equal(result.BlockedBy, []string{"a", "z"}) || result.Max == nil {
		t.Fatalf("unexpected local correlation result: %+v", result)
	}
	checkAlphaNear(t, "max correlation", *result.Max, 1)

	reference := []AlphaPnL{{Date: candidate.Daily[3].Date, PnL: -3}, {Date: "2023-01-01", PnL: 100}, {Date: candidate.Daily[1].Date, PnL: -1}}
	comparison, err := CompareAlphaPnL(candidate, reference)
	if err != nil || comparison.Overlap != 2 || comparison.Correlation == nil {
		t.Fatalf("date-aligned comparison = %+v, %v", comparison, err)
	}
	checkAlphaNear(t, "reference correlation", *comparison.Correlation, -1)
	if _, err := CompareAlphaPnL(candidate, append(reference, reference[0])); err == nil {
		t.Fatal("accepted a duplicate reference date")
	}
}
