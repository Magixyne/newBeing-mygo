package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
)

type HoldoutInput struct {
	DatasetID  string       `json:"datasetId"`
	StrategyID string       `json:"strategyId"`
	Candidates []Parameters `json:"candidates"`
	Config     Config       `json:"config"`
	Split      int          `json:"splitIndex"`
}

type Boundary struct {
	Start   int   `json:"startIndex"`
	End     int   `json:"endIndexExclusive"`
	StartAt int64 `json:"startTime"`
	EndAt   int64 `json:"endTimeExclusive"`
}

type HoldoutResult struct {
	ID            string       `json:"reportId"`
	EngineVersion string       `json:"engineVersion"`
	CreatedAt     int64        `json:"createdAt"`
	Input         HoldoutInput `json:"input"`
	Train         Boundary     `json:"trainingBoundary"`
	Test          Boundary     `json:"holdoutBoundary"`
	Training      []Result     `json:"training"`
	Holdout       Result       `json:"holdout"`
	Selected      int          `json:"selectedCandidateIndex"`
}

func EvaluateHoldout(ctx context.Context, m Market, bars []Candle, interval int64, input HoldoutInput) (HoldoutResult, error) {
	if input.DatasetID == "" || interval <= 0 || input.Split < 2 || input.Split > len(bars)-2 || len(input.Candidates) < 1 || len(input.Candidates) > 100 {
		return HoldoutResult{}, errors.New("holdout requires a frozen spot dataset, two bars per segment, and 1–100 candidates")
	}
	if err := ValidateHistory(bars, interval); err != nil {
		return HoldoutResult{}, err
	}
	config := input.Config
	bound := func(start, end int) Boundary {
		return Boundary{Start: start, End: end, StartAt: bars[start].Timestamp, EndAt: bars[end-1].Timestamp + interval}
	}
	report := HoldoutResult{EngineVersion: Version, Input: input, Train: bound(0, input.Split), Test: bound(input.Split, len(bars)),
		Training: make([]Result, 0, len(input.Candidates))}
	keys := map[string]bool{}
	var bestKey string
	for idx, p := range input.Candidates {
		if err := ctx.Err(); err != nil {
			return HoldoutResult{}, err
		}
		_, params, _, err := buildStrategy(input.StrategyID, p)
		if err != nil {
			return HoldoutResult{}, err
		}
		if err = validateCandidate(input.StrategyID, params); err != nil {
			return HoldoutResult{}, err
		}
		key, err := parameterKey(params)
		if err != nil {
			return HoldoutResult{}, err
		}
		if keys[key] {
			return HoldoutResult{}, errors.New("duplicate candidates after resolving defaults")
		}
		keys[key] = true
		run, err := Backtest(m, bars[:input.Split], input.StrategyID, params, config)
		if err != nil {
			return HoldoutResult{}, err
		}
		if !Finite(run.Metrics.TotalReturn) {
			return HoldoutResult{}, errors.New("non-finite training return")
		}
		report.Training = append(report.Training, run)
		best := report.Training[report.Selected].Metrics.TotalReturn
		if idx == 0 || run.Metrics.TotalReturn > best || run.Metrics.TotalReturn == best && key < bestKey {
			report.Selected, bestKey = idx, key
		}
	}
	run, err := Backtest(m, bars[input.Split:], input.StrategyID, report.Training[report.Selected].Parameters, config)
	if err != nil {
		return HoldoutResult{}, err
	}
	report.Holdout = run
	return report, nil
}

func parameterKey(params Parameters) (string, error) {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	pairs := make([][2]any, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, [2]any{k, params[k]})
	}
	b, err := json.Marshal(pairs)
	return string(b), err
}

func validateCandidate(strategy string, params Parameters) error {
	for _, k := range []string{"fastPeriod", "slowPeriod", "period", "lookback"} {
		if n, ok := params[k].(float64); ok && (n < 2 || n > 500 || n != math.Trunc(n)) {
			return fmt.Errorf("%s must be an integer from 2 to 500", k)
		}
	}
	switch strategy {
	case "sma-crossover":
		if params.number("fastPeriod") >= params.number("slowPeriod") {
			return errors.New("fastPeriod must be below slowPeriod")
		}
	case "momentum-reversal":
		if params.number("thresholdPct") < 0 {
			return errors.New("thresholdPct must be nonnegative")
		}
	case "rsi-mean-reversion":
		low, exit := params.number("oversold"), params.number("exitLong")
		if low < 1 || low > 49 || exit < low+1 || exit > 99 {
			return errors.New("invalid RSI levels")
		}
	}
	return nil
}
