package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

func (s *Store) Result(ctx context.Context, id string) (engine.Result, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return engine.Result{}, err
	}
	result, err := decode[engine.Result](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_results WHERE id=?", id))
	if err != nil {
		return engine.Result{}, err
	}
	return result, s.LiveAllowed(ctx)
}

func (s *Store) Sweep(ctx context.Context, id string) (engine.SweepResult, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return engine.SweepResult{}, err
	}
	result, err := decode[engine.SweepResult](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_sweeps WHERE id=?", id))
	if err != nil {
		return engine.SweepResult{}, err
	}
	return result, s.LiveAllowed(ctx)
}

func (s *Store) SaveSweep(ctx context.Context, data Dataset, result engine.SweepResult) (engine.SweepResult, error) {
	if data.Market != result.Market {
		return engine.SweepResult{}, errors.New("sweep and dataset markets differ")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		id, err := putDataset(ctx, tx, data)
		if err != nil {
			return err
		}
		result.DatasetID, result.ID, result.CreatedAt = id, newID(), time.Now().UnixMilli()
		payload, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_sweeps VALUES (?,?,?,?)", result.ID, id, result.CreatedAt, payload)
		return err
	})
	return result, err
}

func putResult(ctx context.Context, tx *sql.Tx, datasetID string, result engine.Result) (engine.Result, error) {
	result.DatasetID = datasetID
	result.ResultID = newID()
	result.CreatedAt = time.Now().UnixMilli()
	payload, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO desktop_results VALUES (?,?,?,?)", result.ResultID, datasetID, result.CreatedAt, payload)
	return result, err
}

func (s *Store) Evaluation(ctx context.Context, id string) (engine.HoldoutResult, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return engine.HoldoutResult{}, err
	}
	saved, err := decode[engine.HoldoutResult](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_evaluations WHERE id=?", id))
	if err != nil {
		return saved, err
	}
	return saved, s.LiveAllowed(ctx)
}

func (s *Store) SaveEvaluation(ctx context.Context, data Dataset, r engine.HoldoutResult) (engine.HoldoutResult, error) {
	if len(r.Training) == 0 || r.Train.Start != 0 || r.Train.End < 2 || r.Test.Start != r.Train.End ||
		r.Test.End != len(data.History.Bars) || r.Test.End-r.Test.Start < 2 || r.Holdout.Market != data.Market {
		return engine.HoldoutResult{}, errors.New("evaluation and candle segments do not match")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		segment := func(from, to int) (string, error) {
			slice := data
			slice.History.Bars = data.History.Bars[from:to]
			return putDataset(ctx, tx, slice)
		}
		trainID, err := segment(r.Train.Start, r.Train.End)
		if err != nil {
			return err
		}
		testID, err := segment(r.Test.Start, r.Test.End)
		if err != nil {
			return err
		}
		for i, run := range r.Training {
			if run.Market != data.Market {
				return errors.New("training run market mismatch")
			}
			run.Segment = "training"
			r.Training[i], err = putResult(ctx, tx, trainID, run)
			if err != nil {
				return err
			}
		}
		r.Holdout.Segment = "holdout"
		r.Holdout, err = putResult(ctx, tx, testID, r.Holdout)
		if err != nil {
			return err
		}
		r.ID, r.CreatedAt = newID(), time.Now().UnixMilli()
		payload, err := json.Marshal(r)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_evaluations VALUES (?,?,?,?)", r.ID, r.Input.DatasetID, r.CreatedAt, payload)
		return err
	})
	return r, err
}

type EvaluationSummary struct {
	ID      string   `json:"id"`
	Mode    string   `json:"mode"`
	Created int64    `json:"createdAt"`
	Train   *float64 `json:"trainReturn"`
	Test    *float64 `json:"testReturn"`
}

func (s *Store) EvaluationHistory(ctx context.Context, datasetID, strategy string) ([]EvaluationSummary, error) {
	return readLocalList[EvaluationSummary](ctx, s, `
		SELECT json_object('id', id, 'mode', mode, 'createdAt', created_at,
			'trainReturn', train_return, 'testReturn', test_return)
		FROM (
			SELECT id, created_at, 'fixed holdout' AS mode,
				json_extract(payload, '$.training[' || json_extract(payload, '$.selectedCandidateIndex') || '].metrics.totalReturn') AS train_return,
				json_extract(payload, '$.holdout.metrics.totalReturn') AS test_return
			FROM desktop_evaluations
			WHERE dataset_id=?1 AND json_extract(payload, '$.input.strategyId')=?2
			UNION ALL
			SELECT id, created_at, json_extract(payload, '$.input.mode'),
				json_extract(payload, '$.finalTest.training.totalReturn'),
				json_extract(payload, '$.finalTest.holdout.totalReturn')
			FROM desktop_sweeps
			WHERE dataset_id=?1 AND json_extract(payload, '$.strategyId')=?2
		)
		ORDER BY created_at DESC, id DESC LIMIT 12`, datasetID, strategy)
}
