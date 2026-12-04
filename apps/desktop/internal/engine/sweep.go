package engine

import (
	"context"
	"errors"
	"maps"

	"github.com/shopspring/decimal"
)

type SweepInput struct {
	Parameter string   `json:"parameter"`
	From      float64  `json:"from"`
	To        float64  `json:"to"`
	Step      float64  `json:"step"`
	Mode      string   `json:"mode"`
	Metric    string   `json:"selectionMetric,omitempty"`
	MaxDD     *float64 `json:"maxTrainingDrawdown,omitempty"`
}

type Candidate struct {
	Value   float64 `json:"value"`
	Metrics Metrics `json:"metrics"`
}

type Fold struct {
	TrainEnd int     `json:"trainEnd"`
	TestEnd  int     `json:"testEnd"`
	Value    float64 `json:"selectedValue"`
	Training Metrics `json:"training"`
	Holdout  Metrics `json:"holdout"`
}

type SweepResult struct {
	Market
	ID            string      `json:"id"`
	DatasetID     string      `json:"datasetId"`
	CreatedAt     int64       `json:"createdAt"`
	EngineVersion string      `json:"engineVersion"`
	StrategyID    string      `json:"strategyId"`
	Parameters    Parameters  `json:"parameters"`
	Config        Config      `json:"config"`
	Input         SweepInput  `json:"input"`
	Candidates    []Candidate `json:"candidates,omitempty"`
	Validation    []Fold      `json:"validation,omitempty"`
	Final         *Fold       `json:"finalTest,omitempty"`
}

func Sweep(ctx context.Context, m Market, bars []Candle, strategy string, params Parameters, config Config, input SweepInput) (SweepResult, error) {
	if input.Mode != "full-sample" && input.Mode != "walk-forward" {
		return SweepResult{}, errors.New("sweep mode must be full-sample or walk-forward")
	}
	if input.Metric != "" && input.Metric != "totalReturn" && input.Metric != "sharpeRatio" ||
		input.Mode != "walk-forward" && (input.Metric == "sharpeRatio" || input.MaxDD != nil) ||
		input.MaxDD != nil && (!Finite(*input.MaxDD) || *input.MaxDD < 0 || *input.MaxDD > 1) {
		return SweepResult{}, errors.New("invalid walk-forward selection metric or drawdown cap")
	}
	_, p, _, err := buildStrategy(strategy, params)
	if err != nil {
		return SweepResult{}, err
	}
	candidates, err := SweepCandidates(p, input)
	if err != nil {
		return SweepResult{}, err
	}
	result := SweepResult{Market: m, EngineVersion: Version, StrategyID: strategy, Parameters: p, Config: config, Input: input}
	execute := func(start, end int, trial Parameters) (Candidate, error) {
		if err := ctx.Err(); err != nil {
			return Candidate{}, err
		}
		run, err := Backtest(m, bars[start:end], strategy, trial, config)
		return Candidate{Value: trial.number(input.Parameter), Metrics: run.Metrics}, err
	}
	if input.Mode == "full-sample" {
		for _, p := range candidates {
			run, err := execute(0, len(bars), p)
			if err != nil {
				return SweepResult{}, err
			}
			result.Candidates = append(result.Candidates, run)
		}
		return result, nil
	}
	n := len(bars)
	boundaries := []int{n / 2, n * 6 / 10, n * 7 / 10, n * 8 / 10, n}
	for i, train := range boundaries[:4] {
		test := boundaries[i+1]
		if train < 2 || test-train < 2 {
			return SweepResult{}, errors.New("each training, validation and final-test segment requires two bars")
		}
		var best Candidate
		var bestScore float64
		found := false
		bestIndex := 0
		for n, p := range candidates {
			proposal, err := execute(0, train, p)
			if err != nil {
				return SweepResult{}, err
			}
			if input.MaxDD != nil && proposal.Metrics.MaxDrawdown > *input.MaxDD {
				continue
			}
			score := proposal.Metrics.TotalReturn
			if input.Metric == "sharpeRatio" {
				if proposal.Metrics.SharpeRatio == nil {
					continue
				}
				score = *proposal.Metrics.SharpeRatio
			}
			if !found || score > bestScore {
				best, bestScore, found, bestIndex = proposal, score, true, n
			}
		}
		if !found {
			return SweepResult{}, errors.New("no candidate met the training drawdown and finite scoring requirements")
		}
		holdout, err := execute(train, test, candidates[bestIndex])
		if err != nil {
			return SweepResult{}, err
		}
		fold := Fold{train, test, best.Value, best.Metrics, holdout.Metrics}
		if i == 3 {
			result.Final = &fold
		} else {
			result.Validation = append(result.Validation, fold)
		}
	}
	return result, nil
}

func SweepCandidates(params Parameters, input SweepInput) ([]Parameters, error) {
	if _, ok := params[input.Parameter].(float64); !ok {
		return nil, errors.New("select a numeric strategy parameter")
	}
	if !Finite(input.From) || !Finite(input.To) || !Finite(input.Step) || input.Step <= 0 || input.To < input.From {
		return nil, errors.New("sweep requires finite ascending values and positive step")
	}
	candidates := make([]Parameters, 0, 100)
	for value, step, end := decimal.NewFromFloat(input.From), decimal.NewFromFloat(input.Step), decimal.NewFromFloat(input.To); !value.GreaterThan(end); value = value.Add(step) {
		number := value.InexactFloat64()
		// The exact grid is strictly ascending, so equal float values must be adjacent.
		if n := len(candidates); n == 100 || n > 0 && candidates[n-1].number(input.Parameter) == number {
			return nil, errors.New("sweep requires at most 100 distinct candidates at the requested precision")
		}
		p := maps.Clone(params)
		p[input.Parameter] = number
		candidates = append(candidates, p)
	}
	return candidates, nil
}
