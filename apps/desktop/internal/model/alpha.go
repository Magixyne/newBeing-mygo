package model

import (
	"errors"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

var (
	ErrAlphaCorrelation = errors.New("alpha run exceeds the local pool correlation limit")
	ErrResearchBusy     = errors.New("all research workers are busy")
)

type AlphaDatasetSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Currency  string `json:"currency"`
	Source    string `json:"source"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	Sessions  int    `json:"sessions"`
}

type AlphaRunSummary struct {
	ID      string              `json:"id"`
	Input   engine.AlphaInput   `json:"input"`
	Metrics engine.AlphaMetrics `json:"metrics"`
}

type AlphaPoolEntry struct {
	RunID       string                  `json:"run_id"`
	Hypothesis  string                  `json:"hypothesis"`
	Input       engine.AlphaInput       `json:"input"`
	Metrics     engine.AlphaMetrics     `json:"metrics"`
	Screen      engine.AlphaScreen      `json:"screen"`
	Correlation engine.AlphaCorrelation `json:"correlation"`
	Feedback    []AlphaFeedback         `json:"feedback"`
}

type AlphaFeedback struct {
	// Status is a free-text label for manually recorded local evidence.
	Status    string `json:"status"`
	Reference string `json:"reference,omitempty"`
	Notes     string `json:"notes,omitempty"`
}

type AlphaCapture struct {
	Exchange string   `json:"exchange"`
	Symbols  []string `json:"symbols"`
	Count    int      `json:"count"`
}

type AlphaReview struct {
	Run            engine.AlphaRun                `json:"run"`
	Screen         engine.AlphaScreen             `json:"screen"`
	SubUniverses   map[string]engine.AlphaMetrics `json:"sub_universes,omitempty"`
	MissingSamples map[string]string              `json:"missing_samples,omitempty"`
}
