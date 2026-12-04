package store

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func TestAlphaPersistenceAndReplayBarrier(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2024, 1, 8, 10, 0, 0, 0, time.UTC)
	data := engine.AlphaDataset{Name: "test panel", Currency: "USD", Source: "fixture"}
	open := 100.0
	for i := range 2 {
		at := base.AddDate(0, 0, i)
		data.Sessions = append(data.Sessions, engine.AlphaSession{
			Date: at.Format(time.DateOnly), OpenAt: at, CloseAt: at.Add(6 * time.Hour),
			Assets: map[string]engine.AlphaObservation{
				"A": {Open: &open, AvailableAt: at, Values: map[string]*float64{"signal": &open}},
				"B": {Open: &open},
			},
		})
	}
	summary, err := s.SaveAlphaDataset(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := s.SaveAlphaDataset(ctx, data)
	if err != nil || repeated != summary {
		t.Fatalf("dataset save was not idempotent: %+v, %v", repeated, err)
	}
	changed := data.Sessions[0].Assets["A"]
	changed.AvailableAt = changed.AvailableAt.Add(time.Hour)
	data.Sessions[0].Assets["A"] = changed
	different, err := s.SaveAlphaDataset(ctx, data)
	if err != nil || different.ID == summary.ID {
		t.Fatalf("availability change did not change dataset identity: %+v, %v", different, err)
	}
	frozen, err := s.AlphaDataset(ctx, summary.ID)
	if err != nil || !frozen.Sessions[0].Assets["A"].AvailableAt.Equal(base) {
		t.Fatalf("original dataset lost its availability time: %+v, %v", frozen, err)
	}
	listed, err := s.AlphaDatasets(ctx)
	if err != nil || len(listed) != 2 || listed[0].ID >= listed[1].ID {
		t.Fatalf("unexpected dataset discovery: %+v, %v", listed, err)
	}

	run, err := s.SaveAlphaRun(ctx, engine.AlphaRun{EngineVersion: engine.AlphaVersion, Input: engine.AlphaInput{DatasetID: summary.ID, Expression: "signal"}})
	if err != nil {
		t.Fatal(err)
	}
	runID := run.ID
	run.ID = "supplied ID"
	run, err = s.SaveAlphaRun(ctx, run)
	if err != nil || run.ID != runID {
		t.Fatalf("run save was not idempotent: %+v, %v", run, err)
	}
	legacy, found, err := s.AlphaReview(ctx, runID)
	if err != nil || found || legacy.Run.ID != runID {
		t.Fatalf("run saved without a review: %+v, found %t, %v", legacy, found, err)
	}
	review := model.AlphaReview{
		Run: run, Screen: engine.AlphaScreen{LocalPass: true},
		SubUniverses:   map[string]engine.AlphaMetrics{"TOP1000": {Sessions: 2}},
		MissingSamples: map[string]string{"TOP500": "no recorded membership"},
	}
	if _, err := s.SaveAlphaReview(ctx, review); err != nil {
		t.Fatal(err)
	}
	retry := review
	retry.Screen.LocalPass = false
	repeatedReview, err := s.SaveAlphaReview(ctx, retry)
	if err != nil || repeatedReview.Run.ID != runID || !repeatedReview.Screen.LocalPass {
		t.Fatalf("retry replaced an immutable review: %+v, %v", repeatedReview, err)
	}
	savedReview, found, err := s.AlphaReview(ctx, runID)
	if err != nil || !found || savedReview.SubUniverses["TOP1000"].Sessions != 2 || savedReview.MissingSamples["TOP500"] != "no recorded membership" {
		t.Fatalf("saved review lost evidence: %+v, found %t, %v", savedReview, found, err)
	}
	invalid := review
	invalid.Run.ID = ""
	invalid.Run.Input.Expression = "alternate_signal"
	invalid.SubUniverses = map[string]engine.AlphaMetrics{"TOP1000": {Returns: math.NaN()}}
	if _, err := s.SaveAlphaReview(ctx, invalid); err == nil {
		t.Fatal("non-serializable review was published")
	}
	runs, err := s.AlphaRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].ID != runID || runs[0].Input.Expression != "signal" {
		t.Fatalf("review save did not publish atomically: %+v, %v", runs, err)
	}
	if _, err := s.AdmitAlpha(ctx, runID, "hypothesis", engine.AlphaScreen{}); err == nil {
		t.Fatal("non-passing screen admitted")
	}
	screen := engine.AlphaScreen{LocalPass: true}
	entry, err := s.AdmitAlpha(ctx, runID, "hypothesis", screen)
	if err != nil || entry.RunID != runID {
		t.Fatalf("admission failed: %+v, %v", entry, err)
	}
	entry, err = s.AdmitAlpha(ctx, runID, "alternate hypothesis", screen)
	if err != nil || entry.Hypothesis != "hypothesis" {
		t.Fatalf("repeat admission replaced the hypothesis: %+v, %v", entry, err)
	}
	feedback := model.AlphaFeedback{Status: "reviewed", Notes: "checked manually"}
	for range 2 {
		entry, err = s.RecordAlphaFeedback(ctx, runID, feedback)
		if err != nil || len(entry.Feedback) != 1 || entry.Feedback[0] != feedback {
			t.Fatalf("feedback was not idempotent: %+v, %v", entry, err)
		}
	}
	pool, err := s.AlphaPool(ctx)
	if err != nil || len(pool) != 1 || len(pool[0].Feedback) != 1 {
		t.Fatalf("unexpected pool contents: %+v, %v", pool, err)
	}

	bars := make([]engine.Candle, 4)
	for i := range bars {
		bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * time.Minute).UnixMilli(), Open: 100, High: 110, Low: 90, Close: 102, Volume: 20}
	}
	replayData := model.Dataset{
		Market:  engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"},
		History: model.History{Source: "fixture", Bars: bars},
	}
	replay, err := s.StartReplay(ctx, replayData, base.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, datasetErr := s.AlphaDataset(ctx, summary.ID)
	_, datasetsErr := s.AlphaDatasets(ctx)
	_, runErr := s.AlphaRun(ctx, runID)
	_, runsErr := s.AlphaRuns(ctx)
	_, _, reviewErr := s.AlphaReview(ctx, runID)
	_, poolErr := s.AlphaPool(ctx)
	_, saveDatasetErr := s.SaveAlphaDataset(ctx, data)
	_, saveRunErr := s.SaveAlphaRun(ctx, run)
	_, saveReviewErr := s.SaveAlphaReview(ctx, review)
	_, admitErr := s.AdmitAlpha(ctx, runID, "hypothesis", screen)
	_, feedbackErr := s.RecordAlphaFeedback(ctx, runID, feedback)
	for _, err := range []error{datasetErr, datasetsErr, runErr, runsErr, reviewErr, poolErr, saveDatasetErr, saveRunErr, saveReviewErr, admitErr, feedbackErr} {
		if !errors.Is(err, model.ErrReplay) {
			t.Errorf("alpha operation bypassed active Replay: %v", err)
		}
	}
	if _, err := s.ReplayCommand(ctx, replay.ID, replay.Revision, model.ReplayCommand{Action: "finish"}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.db.ExecContext(ctx, "UPDATE desktop_alpha_reviews SET payload=? WHERE run_id=?", []byte(`{}`), runID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AlphaReview(ctx, runID); err == nil {
		t.Fatal("tampered review passed digest verification")
	}
	if _, err := s.SaveAlphaReview(ctx, review); err == nil {
		t.Fatal("review retry replaced a tampered artifact")
	}

	if _, err := s.db.ExecContext(ctx, "UPDATE desktop_alpha_runs SET payload=? WHERE id=?", []byte(`{}`), runID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AlphaRuns(ctx); err == nil {
		t.Fatal("run discovery exposed a tampered run")
	}
	if _, err := s.AlphaRun(ctx, runID); err == nil {
		t.Fatal("tampered run passed digest verification")
	}
	if _, err := s.AlphaPool(ctx); err == nil {
		t.Fatal("pool exposed a tampered run")
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE desktop_alpha_datasets SET payload=? WHERE id=?", []byte(`{}`), summary.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AlphaDataset(ctx, summary.ID); err == nil {
		t.Fatal("tampered dataset passed digest verification")
	}
	if _, err := s.AlphaDatasets(ctx); err == nil {
		t.Fatal("dataset discovery exposed a tampered dataset")
	}
	if _, err := s.SaveAlphaDataset(ctx, frozen); err == nil {
		t.Fatal("dataset retry accepted a tampered artifact")
	}
	if _, err := s.SaveAlphaRun(ctx, run); err == nil {
		t.Fatal("run attached to a tampered dataset")
	}
}

func TestAlphaCatalogVerifiesCachedDatasetIdentity(t *testing.T) {
	ctx := t.Context()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	base := time.Date(2025, 1, 1, 9, 0, 0, 0, time.UTC)
	panel := func(keys []string) engine.AlphaDataset {
		data := engine.AlphaDataset{Name: "frozen Alpha fixture", Currency: "USD", Source: "fixture"}
		for i := range 3 {
			at := base.AddDate(0, 0, i)
			assets := make(map[string]engine.AlphaObservation, len(keys))
			for _, key := range keys {
				value := float64(int(key[0]) + i)
				assets[key] = engine.AlphaObservation{AvailableAt: at, Values: map[string]*float64{"signal": &value}, Source: "recorded fixture"}
			}
			data.Sessions = append(data.Sessions, engine.AlphaSession{Date: at.Format(time.DateOnly), OpenAt: at, CloseAt: at.Add(6 * time.Hour), Assets: assets})
		}
		return data
	}

	original := panel([]string{"C", "A", "B"})
	saved, err := db.SaveAlphaDataset(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	reordered := panel([]string{"B", "A", "C"})
	if again, err := db.SaveAlphaDataset(ctx, reordered); err != nil || again != saved {
		t.Fatalf("asset map insertion order changed immutable identity: %+v, %v", again, err)
	}
	readPayload := func(t *testing.T, id string) []byte {
		t.Helper()
		var payload []byte
		if err := db.db.QueryRowContext(ctx, "SELECT payload FROM desktop_alpha_datasets WHERE id=?", id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	writePayload := func(t *testing.T, payload []byte) {
		t.Helper()
		if _, err := db.db.ExecContext(ctx, "UPDATE desktop_alpha_datasets SET payload=? WHERE id=?", payload, saved.ID); err != nil {
			t.Fatal(err)
		}
	}
	originalPayload := readPayload(t, saved.ID)
	want := []model.AlphaDatasetSummary{saved}
	for _, tc := range []struct {
		name   string
		change func(*engine.AlphaObservation)
	}{
		{"feature", func(o *engine.AlphaObservation) {
			value := 300.0
			o.Values["signal"] = &value
		}},
		{"availability", func(o *engine.AlphaObservation) { o.AvailableAt = o.AvailableAt.Add(time.Minute) }},
		{"provenance", func(o *engine.AlphaObservation) { o.Source = "different observation source" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := panel([]string{"A", "B", "C"})
			obs := modified.Sessions[1].Assets["B"]
			tc.change(&obs)
			modified.Sessions[1].Assets["B"] = obs
			variant, err := db.SaveAlphaDataset(ctx, modified)
			if err != nil || variant.ID == saved.ID {
				t.Fatalf("observation change did not produce a distinct frozen dataset: %+v, %v", variant, err)
			}
			want = append(want, variant)
			slices.SortFunc(want, func(a, b model.AlphaDatasetSummary) int { return strings.Compare(a.ID, b.ID) })
			if warm, err := db.AlphaDatasets(ctx); err != nil || !slices.Equal(warm, want) {
				t.Fatalf("warm catalog did not return all frozen summaries ordered by ID: %+v, %v", warm, err)
			}
			// Swap in valid data with the same summary fields under the original ID.
			wrongPayload := readPayload(t, variant.ID)
			writePayload(t, wrongPayload)
			defer writePayload(t, originalPayload)
			if listed, err := db.AlphaDatasets(ctx); listed != nil || err == nil || err.Error() != "frozen alpha dataset failed digest verification" {
				t.Fatalf("warm catalog trusted a swapped payload: %+v, %v", listed, err)
			}
			if _, err := db.SaveAlphaDataset(ctx, reordered); err == nil || !slices.Equal(readPayload(t, saved.ID), wrongPayload) {
				t.Fatalf("retry accepted or rewrote a corrupted artifact: %v", err)
			}
		})
	}
	if restored, err := db.AlphaDatasets(ctx); err != nil || !slices.Equal(restored, want) {
		t.Fatalf("restored data did not match its frozen summaries: %+v, %v", restored, err)
	}
}
