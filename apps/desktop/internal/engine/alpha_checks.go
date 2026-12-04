package engine

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	alphaPass        = "pass"
	alphaFail        = "fail"
	alphaUnavailable = "unavailable"
)

// ScreenAlpha applies the local checks for which the run has supporting data.
func ScreenAlpha(run AlphaRun, subs map[string]AlphaRun) AlphaScreen {
	metrics := run.Metrics
	checks := []AlphaCheck{
		alphaMetricCheck("max_weight", "Maximum single-name weight must be below 10% of the book.", &metrics.MaxWeight, new(0.10), func(v float64) bool { return v < 0.10 }),
		alphaMetricCheck("sharpe", "Annualized sample Sharpe must exceed 1.58.", metrics.Sharpe, new(1.58), func(v float64) bool { return v > 1.58 }),
		alphaMetricCheck("fitness", "Fitness must exceed 1.0.", metrics.Fitness, new(1.0), func(v float64) bool { return v > 1 }),
		alphaMetricCheck("turnover", "Average daily turnover must exceed 1% and stay below 70%.", &metrics.Turnover, nil, func(v float64) bool { return v > 0.01 && v < 0.70 }),
		alphaISLadder(run),
	}
	if strings.EqualFold(run.Input.Settings.Universe, "TOP3000") {
		for _, sub := range []struct {
			name string
			size int
		}{{"TOP1000", 1000}, {"TOP500", 500}} {
			name := "sub_" + strings.ToLower(sub.name)
			detail := fmt.Sprintf("%s Sharpe must reach 0.75 × √(%d/3000) × the TOP3000 Sharpe.", sub.name, sub.size)
			if !alphaKnown(metrics.Sharpe) {
				checks = append(checks, AlphaCheck{Name: name, Status: alphaUnavailable, Detail: "TOP3000 Sharpe is unavailable."})
				continue
			}
			cutoff := 0.75 * math.Sqrt(float64(sub.size)/3000) * *metrics.Sharpe
			checks = append(checks, alphaMetricCheck(name, detail, subs[sub.name].Metrics.Sharpe, &cutoff, func(v float64) bool { return v >= cutoff }))
		}
	}
	localPass := true
	for _, check := range checks {
		localPass = localPass && check.Status == alphaPass
	}
	checks = append(checks,
		AlphaCheck{Name: "weight_count", Status: alphaUnavailable, Detail: "The required instrument count and day coverage are unpublished."},
		AlphaCheck{Name: "production_correlation", Status: alphaUnavailable, Detail: "Production alpha PnL is unavailable to the local workstation."},
	)
	return AlphaScreen{LocalPass: localPass, Checks: checks}
}

func alphaKnown(value *float64) bool { return value != nil && Finite(*value) }

func alphaMetricCheck(name, detail string, value, cutoff *float64, pass func(float64) bool) AlphaCheck {
	check := AlphaCheck{Name: name, Status: alphaUnavailable, Threshold: cutoff, Detail: detail}
	if alphaKnown(value) {
		check.Value = value
		check.Status = alphaFail
		if pass(*value) {
			check.Status = alphaPass
		}
	}
	return check
}

func alphaISLadder(run AlphaRun) AlphaCheck {
	check := AlphaCheck{Name: "is_ladder", Status: alphaUnavailable}
	days, err := alphaOrderPnL(run.Daily)
	if err != nil || len(days) == 0 {
		check.Detail = "Dated in-sample PnL is unavailable."
		return check
	}
	start, _ := parseAlphaDate(days[0].Date)
	end, _ := parseAlphaDate(days[len(days)-1].Date)
	if !alphaKnown(run.Metrics.Sharpe) || !Finite(run.Metrics.Turnover) {
		check.Detail = "In-sample Sharpe and turnover are required."
		return check
	}
	const floor = 1.59
	if *run.Metrics.Sharpe < floor {
		return AlphaCheck{Name: check.Name, Status: alphaFail, Value: run.Metrics.Sharpe, Threshold: new(floor), Detail: "Full in-sample Sharpe is below 1.59."}
	}
	thresholds := [...]float64{2.38, 2.38, 2.38, 2.38, 2.22, 2.06, 1.90, 1.74, 1.59}
	for i, cutoff := range thresholds {
		years := i + 2
		window := alphaTrailingStart(end, years)
		label := window.Format(time.DateOnly)
		first := sort.Search(len(days), func(i int) bool { return days[i].Date >= label })
		if start.After(window) || len(days)-first < 2 {
			check.Detail = fmt.Sprintf("At least %d years of in-sample history are needed for this rung.", years)
			return check
		}
		sharpe := alphaSharpe(days[first:])
		if sharpe == nil {
			check.Detail = fmt.Sprintf("The trailing %d-year sample Sharpe is unavailable.", years)
			return check
		}
		if *sharpe < floor {
			return AlphaCheck{Name: check.Name, Status: alphaFail, Value: sharpe, Threshold: new(floor), Detail: fmt.Sprintf("Trailing %d-year Sharpe is below 1.59.", years)}
		}
		if run.Metrics.Turnover < 0.30 {
			cutoff *= 0.85
		}
		if *sharpe > cutoff {
			return AlphaCheck{Name: check.Name, Status: alphaPass, Value: sharpe, Threshold: &cutoff, Detail: fmt.Sprintf("Trailing %d-year Sharpe exceeds the pass threshold.", years)}
		}
		if i == len(thresholds)-1 {
			return AlphaCheck{Name: check.Name, Status: alphaPass, Value: sharpe, Threshold: new(floor), Detail: "No trailing window fell below the failure threshold through year 10."}
		}
	}
	return check
}

func alphaTrailingStart(end time.Time, years int) time.Time {
	anchor := end.AddDate(-years, 0, 0)
	if anchor.Month() != end.Month() {
		// February 29 normalizes to March 1 in a non-leap year.
		return anchor
	}
	return anchor.AddDate(0, 0, 1)
}

// AlphaSelfCorrelation checks known, comparable local peers on shared dates.
func AlphaSelfCorrelation(candidate AlphaRun, peers []AlphaRun) AlphaCorrelation {
	result := AlphaCorrelation{BlockedBy: make([]string, 0)}
	days, err := alphaOrderPnL(candidate.Daily)
	ready := err == nil && len(days) != 0 && alphaKnown(candidate.Metrics.Sharpe) && candidate.Currency != "" && candidate.EngineVersion != ""
	if ready {
		end, _ := parseAlphaDate(days[len(days)-1].Date)
		start := alphaTrailingStart(end, 4).Format(time.DateOnly)
		first := sort.Search(len(days), func(i int) bool { return days[i].Date >= start })
		days = days[first:]
	}
	for _, peer := range peers {
		if candidate.ID != "" && candidate.ID == peer.ID {
			continue
		}
		if !ready || peer.ID == "" || peer.Currency != candidate.Currency || peer.EngineVersion != candidate.EngineVersion || !alphaKnown(peer.Metrics.Sharpe) {
			result.Unavailable++
			continue
		}
		other, err := alphaOrderPnL(peer.Daily)
		if err != nil {
			result.Unavailable++
			continue
		}
		_, correlation := alphaJoinedCorrelation(days, other, 250)
		if correlation == nil {
			result.Unavailable++
			continue
		}
		result.Compared++
		if result.Max == nil || *correlation > *result.Max {
			result.Max = correlation
		}
		peerSharpe := *peer.Metrics.Sharpe
		if *correlation >= 0.70 && *candidate.Metrics.Sharpe < peerSharpe+0.10*math.Abs(peerSharpe) {
			result.BlockedBy = append(result.BlockedBy, peer.ID)
		}
	}
	slices.Sort(result.BlockedBy)
	result.BlockedBy = slices.Compact(result.BlockedBy)
	return result
}

// CompareAlphaPnL reports exact-date overlap with a user-supplied daily PnL series.
func CompareAlphaPnL(run AlphaRun, reference []AlphaPnL) (AlphaPnLComparison, error) {
	other, err := alphaOrderPnL(reference)
	if err != nil {
		return AlphaPnLComparison{}, fmt.Errorf("reference PnL: %w", err)
	}
	local, err := alphaOrderPnL(run.Daily)
	if err != nil {
		return AlphaPnLComparison{}, fmt.Errorf("local PnL: %w", err)
	}
	count, correlation := alphaJoinedCorrelation(local, other, 2)
	return AlphaPnLComparison{Overlap: count, LocalDays: len(local), ReferenceDays: len(other), Correlation: correlation}, nil
}

type alphaDatedPnL interface {
	alphaPnL() (date string, value float64)
}

func (d AlphaDay) alphaPnL() (string, float64) { return d.Date, d.PnL }
func (d AlphaPnL) alphaPnL() (string, float64) { return d.Date, d.PnL }

func alphaOrderPnL[T alphaDatedPnL](series []T) ([]T, error) {
	var previous string
	sorted := true
	for _, point := range series {
		date, value := point.alphaPnL()
		if _, ok := parseAlphaDate(date); !ok || !Finite(value) {
			return nil, fmt.Errorf("invalid date or nonfinite value at %q", date)
		}
		if date == previous {
			return nil, fmt.Errorf("duplicate date %s", date)
		}
		sorted = sorted && date > previous
		previous = date
	}
	if sorted {
		return series, nil
	}
	ordered := slices.Clone(series)
	slices.SortFunc(ordered, func(a, b T) int {
		left, _ := a.alphaPnL()
		right, _ := b.alphaPnL()
		return strings.Compare(left, right)
	})
	previous = ""
	for _, point := range ordered {
		date, _ := point.alphaPnL()
		if date == previous {
			return nil, fmt.Errorf("duplicate date %s", date)
		}
		previous = date
	}
	return ordered, nil
}

func alphaJoinedPnL[A, B alphaDatedPnL](left []A, right []B, visit func(float64, float64)) {
	i, j := 0, 0
	for i < len(left) && j < len(right) {
		dateX, x := left[i].alphaPnL()
		dateY, y := right[j].alphaPnL()
		switch {
		case dateX < dateY:
			i++
		case dateY < dateX:
			j++
		default:
			visit(x, y)
			i++
			j++
		}
	}
}

func alphaJoinedCorrelation[A, B alphaDatedPnL](left []A, right []B, minimum int) (int, *float64) {
	var count int
	var xScale, yScale float64
	alphaJoinedPnL(left, right, func(x, y float64) {
		count++
		xScale = max(xScale, math.Abs(x))
		yScale = max(yScale, math.Abs(y))
	})
	if count < minimum || xScale == 0 || yScale == 0 {
		return count, nil
	}
	var n, meanX, meanY, xx, yy, xy float64
	alphaJoinedPnL(left, right, func(x, y float64) {
		x /= xScale
		y /= yScale
		n++
		dx, dy := x-meanX, y-meanY
		meanX += dx / n
		meanY += dy / n
		xx += dx * (x - meanX)
		yy += dy * (y - meanY)
		xy += dx * (y - meanY)
	})
	if xx <= 0 || yy <= 0 {
		return count, nil
	}
	correlation := max(-1.0, min(1.0, xy/math.Sqrt(xx)/math.Sqrt(yy)))
	if !Finite(correlation) {
		return count, nil
	}
	return count, &correlation
}
