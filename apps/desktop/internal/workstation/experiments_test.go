package workstation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
)

func TestReviewAlphaBackfillsLegacyRunAndReadsWhileBusy(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacyDB, err := sql.Open("sqlite", filepath.Join(dir, "newbeing-v2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacyDB.Close()
	seedLegacyRun := func(run engine.AlphaRun) string {
		t.Helper()
		payload, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
		if _, err := legacyDB.ExecContext(ctx, "INSERT INTO desktop_alpha_runs VALUES (?,?,?)", id, run.Input.DatasetID, payload); err != nil {
			t.Fatal(err)
		}
		return id
	}
	s := Service{DB: db, Research: NewResearchGate(1)}
	data := engine.AlphaDataset{Name: "Scarce samples", Currency: "USD", Source: "fixture"}
	base := time.Date(2024, 1, 8, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		at := base.AddDate(0, 0, i)
		closeAt := at.Add(6 * time.Hour)
		data.Sessions = append(data.Sessions, engine.AlphaSession{
			Date: at.Format(time.DateOnly), OpenAt: at, CloseAt: closeAt,
			Assets: map[string]engine.AlphaObservation{
				"A": {Open: new(100.0 + float64(i)), AvailableAt: closeAt, Values: map[string]*float64{"signal": new(1.0)}, Universes: []string{"TOP3000", "TOP1000"}},
				"B": {Open: new(100.0 - float64(i)), AvailableAt: closeAt, Values: map[string]*float64{"signal": new(-1.0)}, Universes: []string{"TOP3000", "TOP1000"}},
			},
		})
	}
	dataset, err := db.SaveAlphaDataset(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	in := engine.AlphaInput{DatasetID: dataset.ID, Expression: "signal", Settings: engine.AlphaSettings{Universe: "TOP3000"}}
	run, err := engine.SimulateAlpha(ctx, data, in)
	if err != nil {
		t.Fatal(err)
	}
	legacyID := seedLegacyRun(run)
	review, err := s.ReviewAlpha(ctx, legacyID)
	if err != nil || review.Run.ID != legacyID || review.SubUniverses["TOP1000"].Sessions != 3 || !strings.Contains(review.MissingSamples["TOP500"], "membership") || review.Screen.LocalPass {
		t.Fatalf("legacy review lost scarce-data evidence: %+v, %v", review, err)
	}
	in.Settings.FeeRate = 0.001
	newReview, err := s.RunAlpha(ctx, in)
	if err != nil || newReview.Run.ID == legacyID || newReview.Run.ID == "" {
		t.Fatalf("new run failed to publish: %+v, %v", newReview, err)
	}

	run.EngineVersion = "former-engine"
	oldVersionID := seedLegacyRun(run)
	if _, err := s.ReviewAlpha(ctx, oldVersionID); err == nil || !strings.Contains(err.Error(), "engine version") {
		t.Fatalf("version gate accepted an older engine: %v", err)
	}
	if err := s.Research.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Research.release()
	for _, want := range []model.AlphaReview{review, newReview} {
		got, err := s.ReviewAlpha(ctx, want.Run.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("saved review was unavailable while busy: %+v, %v", got, err)
		}
	}
	if _, err := s.AdmitAlpha(ctx, review.Run.ID, "fixture"); err == nil || !strings.Contains(err.Error(), "passing local screen") {
		t.Fatalf("admission did not use the saved screen while busy: %v", err)
	}
}

type researchTestReader func([]byte) (int, error)

func (r researchTestReader) Read(p []byte) (int, error) { return r(p) }

func TestArbImportHoldsResearchSlotAndRechecksReplay(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := Service{DB: db, Research: NewResearchGate(1)}
	const capture = `{"events":[{"id":"mark-1","instrumentKey":"binance:BTCUSDT","venue":"binance","observedAt":1700000000000,"provenance":"fixture","quality":"ok","kind":"mark","payload":{"kind":"mark","price":"100"}}]}`
	source := strings.NewReader(capture)
	unreadable := researchTestReader(func([]byte) (int, error) {
		t.Fatal("import decoded evidence before admission")
		return 0, errors.New("unexpected read")
	})
	var replay engine.Replay
	r := researchTestReader(func(p []byte) (int, error) {
		if replay.ID != "" {
			return source.Read(p)
		}
		competing, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, importErr := s.ImportArbDataset(competing, unreadable)
		_, alphaErr := s.RunAlpha(competing, engine.AlphaInput{})
		_, dailyErr := s.CaptureAlphaDaily(competing, model.AlphaCapture{})
		_, captureErr := s.CaptureArb(competing, model.CaptureInput{})
		_, runErr := s.RunArb(competing, "", model.ArbRunOptions{})
		_, stressErr := s.RunArbStress(competing, "", engine.ArbStress{})
		for _, err := range []error{importErr, alphaErr, dailyErr, captureErr, runErr, stressErr} {
			if !errors.Is(err, model.ErrResearchBusy) {
				t.Fatalf("competing research was not rejected: %v", err)
			}
		}
		cancel()
		if _, err := s.ImportArbDataset(competing, unreadable); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled admission returned %v", err)
		}
		if datasets, err := db.ArbDatasets(ctx); err != nil || len(datasets) != 0 {
			t.Fatalf("dataset list blocked by running research: %+v, %v", datasets, err)
		}
		base := time.Date(2024, 1, 8, 10, 0, 0, 0, time.UTC)
		bars := make([]engine.Candle, 4)
		for i := range bars {
			bars[i] = engine.Candle{Timestamp: base.Add(time.Duration(i) * time.Minute).UnixMilli(), Open: 100, High: 110, Low: 90, Close: 102, Volume: 20}
		}
		var err error
		replay, err = db.StartReplay(ctx, model.Dataset{
			Market:  engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"},
			History: model.History{Source: "fixture", Bars: bars},
		}, base.Add(2*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return source.Read(p)
	})
	if _, err := s.ImportArbDataset(ctx, r); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("import published while Replay began during decoding: %v", err)
	}
	if _, err := s.ImportArbDataset(ctx, unreadable); !errors.Is(err, model.ErrReplay) {
		t.Fatalf("import did not check Replay before decoding: %v", err)
	}
	if _, err := db.ReplayCommand(ctx, replay.ID, replay.Revision, model.ReplayCommand{Action: "finish"}); err != nil {
		t.Fatal(err)
	}
	if datasets, err := db.ArbDatasets(ctx); err != nil || len(datasets) != 0 {
		t.Fatalf("blocked publication changed saved datasets: %+v, %v", datasets, err)
	}
	if _, err := s.ImportArbDataset(ctx, strings.NewReader(`{"events":[]}`)); err == nil {
		t.Fatal("empty capture was accepted")
	}
	first, err := s.ImportArbDataset(ctx, strings.NewReader(capture))
	if err != nil || first.Events != 1 || first.ID == "" {
		t.Fatalf("import after gate and validation failures: %+v, %v", first, err)
	}
	repeated, err := s.ImportArbDataset(ctx, strings.NewReader(capture))
	if err != nil || repeated.ID != first.ID || repeated.CreatedAt != first.CreatedAt {
		t.Fatalf("import retry changed immutable identity: %+v, %v", repeated, err)
	}
}
