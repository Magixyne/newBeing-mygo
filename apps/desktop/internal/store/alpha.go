package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

const alphaSchema = `
	CREATE TABLE IF NOT EXISTS desktop_alpha_datasets (
		id TEXT PRIMARY KEY, payload BLOB NOT NULL
	);
	CREATE TABLE IF NOT EXISTS desktop_alpha_runs (
		id TEXT PRIMARY KEY, dataset_id TEXT NOT NULL REFERENCES desktop_alpha_datasets(id), payload BLOB NOT NULL
	);
	CREATE TABLE IF NOT EXISTS desktop_alpha_reviews (
		run_id TEXT PRIMARY KEY REFERENCES desktop_alpha_runs(id), digest TEXT NOT NULL, payload BLOB NOT NULL
	);
	CREATE TABLE IF NOT EXISTS desktop_alpha_pool (
		run_id TEXT PRIMARY KEY REFERENCES desktop_alpha_runs(id), payload BLOB NOT NULL
	);
`

type alphaAdmission struct {
	Hypothesis  string                  `json:"hypothesis"`
	Screen      engine.AlphaScreen      `json:"screen"`
	Correlation engine.AlphaCorrelation `json:"correlation"`
	Feedback    []model.AlphaFeedback   `json:"feedback"`
}

func (a alphaAdmission) entry(run engine.AlphaRun) model.AlphaPoolEntry {
	return model.AlphaPoolEntry{
		RunID: run.ID, Hypothesis: a.Hypothesis, Input: run.Input, Metrics: run.Metrics,
		Screen: a.Screen, Correlation: a.Correlation, Feedback: a.Feedback,
	}
}

func summarizeAlphaDataset(id string, data engine.AlphaDataset) model.AlphaDatasetSummary {
	return model.AlphaDatasetSummary{
		ID: id, Name: data.Name, Currency: data.Currency, Source: data.Source,
		StartDate: data.Sessions[0].Date, EndDate: data.Sessions[len(data.Sessions)-1].Date, Sessions: len(data.Sessions),
	}
}

func alphaDatasetPayload(ctx context.Context, q queryer, id string) ([]byte, error) {
	var payload []byte
	if err := q.QueryRowContext(ctx, "SELECT payload FROM desktop_alpha_datasets WHERE id=?", id).Scan(&payload); err != nil {
		return nil, err
	}
	if datasetID(payload) != id {
		return nil, errors.New("frozen alpha dataset failed digest verification")
	}
	return payload, nil
}

func getAlphaDataset(ctx context.Context, q queryer, id string) (engine.AlphaDataset, error) {
	payload, err := alphaDatasetPayload(ctx, q, id)
	if err != nil {
		return engine.AlphaDataset{}, err
	}
	var data engine.AlphaDataset
	if err := json.Unmarshal(payload, &data); err != nil {
		return engine.AlphaDataset{}, err
	}
	if len(data.Sessions) == 0 {
		return engine.AlphaDataset{}, errors.New("frozen alpha dataset has no sessions")
	}
	return data, nil
}

func (s *Store) SaveAlphaDataset(ctx context.Context, data engine.AlphaDataset) (model.AlphaDatasetSummary, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	if err := engine.ValidateAlphaDataset(data); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	id := datasetID(payload)
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO desktop_alpha_datasets VALUES (?,?) ON CONFLICT(id) DO NOTHING", id, payload)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil || inserted != 0 {
			return err
		}
		_, err = alphaDatasetPayload(ctx, tx, id)
		return err
	})
	if err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	return summarizeAlphaDataset(id, data), nil
}

func (s *Store) AlphaDataset(ctx context.Context, id string) (engine.AlphaDataset, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return engine.AlphaDataset{}, err
	}
	data, err := getAlphaDataset(ctx, s.db, id)
	if barrier := s.LiveAllowed(ctx); barrier != nil {
		return engine.AlphaDataset{}, barrier
	}
	return data, err
}

func (s *Store) AlphaDatasets(ctx context.Context) ([]model.AlphaDatasetSummary, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, payload FROM desktop_alpha_datasets
		WHERE NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0) ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []model.AlphaDatasetSummary{}
	for rows.Next() {
		var id string
		var payload sql.RawBytes
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		summary, err := s.alphaCatalog.summary(id, payload)
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	return summaries, nil
}

type alphaCatalog struct {
	mu        sync.Mutex
	summaries map[string]model.AlphaDatasetSummary
}

func (c *alphaCatalog) summary(id string, payload []byte) (model.AlphaDatasetSummary, error) {
	// The cache saves JSON decoding. Rehash each row before returning its metadata.
	if datasetID(payload) != id {
		return model.AlphaDatasetSummary{}, errors.New("frozen alpha dataset failed digest verification")
	}
	c.mu.Lock()
	summary, found := c.summaries[id]
	c.mu.Unlock()
	if found {
		return summary, nil
	}
	var header struct {
		model.AlphaDatasetSummary
		Dates []struct{ Date string } `json:"sessions"`
	}
	if err := json.Unmarshal(payload, &header); err != nil {
		return model.AlphaDatasetSummary{}, err
	}
	if len(header.Dates) == 0 {
		return model.AlphaDatasetSummary{}, errors.New("frozen alpha dataset has no sessions")
	}
	summary = header.AlphaDatasetSummary
	summary.ID, summary.Sessions = id, len(header.Dates)
	summary.StartDate, summary.EndDate = header.Dates[0].Date, header.Dates[len(header.Dates)-1].Date
	c.mu.Lock()
	if len(c.summaries) < 128 {
		if c.summaries == nil {
			c.summaries = make(map[string]model.AlphaDatasetSummary)
		}
		c.summaries[id] = summary
	}
	c.mu.Unlock()
	return summary, nil
}

func decodeAlphaRun(id, dataset string, payload []byte) (engine.AlphaRun, error) {
	if datasetID(payload) != id {
		return engine.AlphaRun{}, errors.New("frozen alpha run failed digest verification")
	}
	var run engine.AlphaRun
	if err := json.Unmarshal(payload, &run); err != nil {
		return engine.AlphaRun{}, err
	}
	if run.ID != "" || run.Input.DatasetID != dataset {
		return engine.AlphaRun{}, errors.New("frozen alpha run has inconsistent identity metadata")
	}
	run.ID = id
	return run, nil
}

func getAlphaRun(ctx context.Context, q queryer, id string) (engine.AlphaRun, error) {
	var dataset string
	var payload []byte
	if err := q.QueryRowContext(ctx, "SELECT dataset_id, payload FROM desktop_alpha_runs WHERE id=?", id).Scan(&dataset, &payload); err != nil {
		return engine.AlphaRun{}, err
	}
	return decodeAlphaRun(id, dataset, payload)
}

func putAlphaRun(ctx context.Context, tx *sql.Tx, run engine.AlphaRun) (engine.AlphaRun, error) {
	if _, err := alphaDatasetPayload(ctx, tx, run.Input.DatasetID); err != nil {
		return engine.AlphaRun{}, err
	}
	run.ID = ""
	payload, err := json.Marshal(run)
	if err != nil {
		return engine.AlphaRun{}, err
	}
	id := datasetID(payload)
	if _, err := tx.ExecContext(ctx, "INSERT INTO desktop_alpha_runs VALUES (?,?,?) ON CONFLICT(id) DO NOTHING", id, run.Input.DatasetID, payload); err != nil {
		return engine.AlphaRun{}, err
	}
	return getAlphaRun(ctx, tx, id)
}

func (s *Store) SaveAlphaRun(ctx context.Context, run engine.AlphaRun) (engine.AlphaRun, error) {
	var frozen engine.AlphaRun
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		var err error
		frozen, err = putAlphaRun(ctx, tx, run)
		return err
	})
	if err != nil {
		return engine.AlphaRun{}, err
	}
	return frozen, nil
}

func (s *Store) AlphaRun(ctx context.Context, id string) (engine.AlphaRun, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return engine.AlphaRun{}, err
	}
	run, err := getAlphaRun(ctx, s.db, id)
	if barrier := s.LiveAllowed(ctx); barrier != nil {
		return engine.AlphaRun{}, barrier
	}
	return run, err
}

func (s *Store) AlphaRuns(ctx context.Context) ([]model.AlphaRunSummary, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, dataset_id, payload FROM desktop_alpha_runs
		WHERE NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0) ORDER BY rowid DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []model.AlphaRunSummary{}
	for rows.Next() {
		var id, dataset string
		var payload []byte
		if err := rows.Scan(&id, &dataset, &payload); err != nil {
			return nil, err
		}
		if datasetID(payload) != id {
			return nil, errors.New("frozen alpha run failed digest verification")
		}
		var summary model.AlphaRunSummary
		if err := json.Unmarshal(payload, &summary); err != nil {
			return nil, err
		}
		if summary.ID != "" || summary.Input.DatasetID != dataset {
			return nil, errors.New("frozen alpha run has inconsistent identity metadata")
		}
		summary.ID = id
		runs = append(runs, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	return runs, nil
}

type alphaReviewArtifact struct {
	RunID          string                         `json:"run_id"`
	Screen         engine.AlphaScreen             `json:"screen"`
	SubUniverses   map[string]engine.AlphaMetrics `json:"sub_universes,omitempty"`
	MissingSamples map[string]string              `json:"missing_samples,omitempty"`
}

func decodeAlphaReview(run engine.AlphaRun, digest string, payload []byte) (model.AlphaReview, error) {
	if datasetID(payload) != digest {
		return model.AlphaReview{}, errors.New("frozen alpha review failed digest verification")
	}
	var artifact alphaReviewArtifact
	if err := json.Unmarshal(payload, &artifact); err != nil {
		return model.AlphaReview{}, err
	}
	if artifact.RunID != run.ID {
		return model.AlphaReview{}, errors.New("frozen alpha review has inconsistent run identity")
	}
	return model.AlphaReview{Run: run, Screen: artifact.Screen, SubUniverses: artifact.SubUniverses, MissingSamples: artifact.MissingSamples}, nil
}

// SaveAlphaReview publishes the run and its review together. The first review for a run is immutable.
func (s *Store) SaveAlphaReview(ctx context.Context, review model.AlphaReview) (model.AlphaReview, error) {
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		if review.Run.EngineVersion != engine.AlphaVersion {
			return errors.New("this AlphaLab run uses a different engine version")
		}
		run, err := putAlphaRun(ctx, tx, review.Run)
		if err != nil {
			return err
		}
		if review.Run.ID != "" && review.Run.ID != run.ID {
			return errors.New("alpha review has inconsistent run identity")
		}
		review.Run = run
		payload, err := json.Marshal(alphaReviewArtifact{
			RunID: run.ID, Screen: review.Screen, SubUniverses: review.SubUniverses, MissingSamples: review.MissingSamples,
		})
		if err != nil {
			return err
		}
		digest := datasetID(payload)
		result, err := tx.ExecContext(ctx, `INSERT INTO desktop_alpha_reviews VALUES (?,?,?)
			ON CONFLICT(run_id) DO NOTHING`, run.ID, digest, payload)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil || inserted == 1 {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT digest, payload FROM desktop_alpha_reviews WHERE run_id=?", run.ID).Scan(&digest, &payload); err != nil {
			return err
		}
		review, err = decodeAlphaReview(run, digest, payload)
		return err
	})
	if err != nil {
		return model.AlphaReview{}, err
	}
	return review, nil
}

// AlphaReview returns the verified run and reports whether a review was saved with it.
func (s *Store) AlphaReview(ctx context.Context, id string) (model.AlphaReview, bool, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return model.AlphaReview{}, false, err
	}
	review, found, err := getAlphaReview(ctx, s.db, id)
	if barrier := s.LiveAllowed(ctx); barrier != nil {
		return model.AlphaReview{}, false, barrier
	}
	return review, found, err
}

func getAlphaReview(ctx context.Context, q queryer, id string) (model.AlphaReview, bool, error) {
	var dataset string
	var digest sql.NullString
	var runPayload, reviewPayload []byte
	err := q.QueryRowContext(ctx, `SELECT r.dataset_id, r.payload, a.digest, a.payload FROM desktop_alpha_runs r
		LEFT JOIN desktop_alpha_reviews a ON r.id=a.run_id WHERE r.id=?`, id).Scan(&dataset, &runPayload, &digest, &reviewPayload)
	if err != nil {
		return model.AlphaReview{}, false, err
	}
	run, err := decodeAlphaRun(id, dataset, runPayload)
	if err != nil {
		return model.AlphaReview{}, false, err
	}
	if run.EngineVersion != engine.AlphaVersion {
		return model.AlphaReview{}, false, errors.New("this AlphaLab run uses a different engine version")
	}
	if !digest.Valid {
		return model.AlphaReview{Run: run}, false, nil
	}
	review, err := decodeAlphaReview(run, digest.String, reviewPayload)
	return review, err == nil, err
}

func getAlphaAdmission(ctx context.Context, q queryer, runID string) (alphaAdmission, error) {
	return decode[alphaAdmission](q.QueryRowContext(ctx, "SELECT payload FROM desktop_alpha_pool WHERE run_id=?", runID))
}

func alphaPoolRunRows(ctx context.Context, tx *sql.Tx) ([]engine.AlphaRun, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.dataset_id, r.payload FROM desktop_alpha_pool p
		JOIN desktop_alpha_runs r ON r.id=p.run_id ORDER BY p.run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []engine.AlphaRun
	for rows.Next() {
		var id, dataset string
		var payload []byte
		if err := rows.Scan(&id, &dataset, &payload); err != nil {
			return nil, err
		}
		run, err := decodeAlphaRun(id, dataset, payload)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) AdmitAlpha(ctx context.Context, runID, hypothesis string, screen engine.AlphaScreen) (model.AlphaPoolEntry, error) {
	var entry model.AlphaPoolEntry
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		run, err := getAlphaRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		admission, err := getAlphaAdmission(ctx, tx, runID)
		if err == nil {
			entry = admission.entry(run)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		hypothesis = strings.TrimSpace(hypothesis)
		if hypothesis == "" {
			return errors.New("alpha admission requires a hypothesis")
		}
		if !screen.LocalPass {
			return errors.New("alpha admission requires a passing local screen")
		}
		peers, err := alphaPoolRunRows(ctx, tx)
		if err != nil {
			return err
		}
		admission = alphaAdmission{
			Hypothesis: hypothesis, Screen: screen, Correlation: engine.AlphaSelfCorrelation(run, peers),
			Feedback: []model.AlphaFeedback{},
		}
		entry = admission.entry(run)
		if len(admission.Correlation.BlockedBy) > 0 {
			return model.ErrAlphaCorrelation
		}
		payload, err := json.Marshal(admission)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_alpha_pool VALUES (?,?)", runID, payload)
		return err
	})
	if err != nil && !errors.Is(err, model.ErrAlphaCorrelation) {
		return model.AlphaPoolEntry{}, err
	}
	return entry, err
}

func (s *Store) AlphaPool(ctx context.Context) ([]model.AlphaPoolEntry, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.run_id, r.dataset_id, r.payload, p.payload FROM desktop_alpha_pool p
		JOIN desktop_alpha_runs r ON r.id=p.run_id
		WHERE NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0) ORDER BY p.run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []model.AlphaPoolEntry{}
	for rows.Next() {
		var id, dataset string
		var runPayload, poolPayload []byte
		if err := rows.Scan(&id, &dataset, &runPayload, &poolPayload); err != nil {
			return nil, err
		}
		run, err := decodeAlphaRun(id, dataset, runPayload)
		if err != nil {
			return nil, err
		}
		var admission alphaAdmission
		if err := json.Unmarshal(poolPayload, &admission); err != nil {
			return nil, err
		}
		entries = append(entries, admission.entry(run))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *Store) RecordAlphaFeedback(ctx context.Context, runID string, feedback model.AlphaFeedback) (model.AlphaPoolEntry, error) {
	var entry model.AlphaPoolEntry
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		if strings.TrimSpace(feedback.Status) == "" {
			return errors.New("alpha feedback requires a status")
		}
		admission, err := getAlphaAdmission(ctx, tx, runID)
		if err != nil {
			return err
		}
		run, err := getAlphaRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		for _, existing := range admission.Feedback {
			if existing == feedback {
				entry = admission.entry(run)
				return nil
			}
		}
		admission.Feedback = append(admission.Feedback, feedback)
		payload, err := json.Marshal(admission)
		if err != nil {
			return err
		}
		entry = admission.entry(run)
		_, err = tx.ExecContext(ctx, "UPDATE desktop_alpha_pool SET payload=? WHERE run_id=?", payload, runID)
		return err
	})
	if err != nil {
		return model.AlphaPoolEntry{}, err
	}
	return entry, nil
}
