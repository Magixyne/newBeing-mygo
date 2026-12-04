package workstation

import (
	"context"
	"errors"
	"reflect"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s Service) Sweep(ctx context.Context, m engine.Market, datasetID, strategy string, params engine.Parameters, config engine.Config, input engine.SweepInput, count int) (engine.SweepResult, error) {
	return s.SweepWindow(ctx, m, strategy, params, config, input, model.CandleWindow{Count: count, DatasetID: datasetID})
}

func (s Service) SweepWindow(ctx context.Context, m engine.Market, strategy string, params engine.Parameters, config engine.Config, input engine.SweepInput, w model.CandleWindow) (engine.SweepResult, error) {
	data, err := s.ResearchHistory(ctx, m, w)
	if err != nil {
		return engine.SweepResult{}, err
	}
	if err := engine.ValidateHistory(data.History.Bars, model.Interval(m.Timeframe).Milliseconds()); err != nil {
		return engine.SweepResult{}, err
	}
	result, err := engine.Sweep(ctx, m, data.History.Bars, strategy, params, config, input)
	if err != nil {
		return result, err
	}
	return s.DB.SaveSweep(ctx, data, result)
}

func (s Service) RerunSweep(ctx context.Context, saved engine.SweepResult) (engine.SweepResult, error) {
	if saved.EngineVersion != engine.Version {
		return engine.SweepResult{}, errors.New("saved sweep belongs to a different engine version")
	}
	data, err := s.DB.ResearchDataset(ctx, saved.DatasetID)
	if err != nil {
		return engine.SweepResult{}, err
	}
	run, err := engine.Sweep(ctx, data.Market, data.History.Bars, saved.StrategyID, saved.Parameters, saved.Config, saved.Input)
	if err != nil {
		return run, err
	}
	run.ID, run.DatasetID, run.CreatedAt = saved.ID, saved.DatasetID, saved.CreatedAt
	if !reflect.DeepEqual(run, saved) {
		return engine.SweepResult{}, errors.New("rerun outcome differs from the saved sweep")
	}
	return s.DB.SaveSweep(ctx, data, run)
}

func (s Service) Evaluate(ctx context.Context, input engine.HoldoutInput) (engine.HoldoutResult, error) {
	data, err := s.DB.ResearchDataset(ctx, input.DatasetID)
	if err != nil {
		return engine.HoldoutResult{}, err
	}
	out, err := engine.EvaluateHoldout(ctx, data.Market, data.History.Bars, model.Interval(data.Timeframe).Milliseconds(), input)
	if err != nil {
		return out, err
	}
	return s.DB.SaveEvaluation(ctx, data, out)
}
