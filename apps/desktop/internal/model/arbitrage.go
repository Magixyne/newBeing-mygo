package model

import (
	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

type EventDatasetInfo struct {
	ID      string `json:"datasetId"`
	Events  int    `json:"events"`
	StartAt int64  `json:"startAt"`
	EndAt   int64  `json:"endAt"`
}

type OpportunityReport struct {
	EventDatasetInfo
	Provenance []string             `json:"provenance"`
	Items      []engine.Opportunity `json:"items"`
}

type ArbDataset struct {
	EventDatasetInfo
	CreatedAt string              `json:"createdAt"`
	Quality   engine.EventQuality `json:"quality"`
}

type PublishedRule struct {
	Hash string                `json:"contentHash"`
	Rule engine.InstrumentRule `json:"rule"`
}

type ArbRunOptions struct {
	Resume          bool `json:"resume,omitempty"`
	StopAfter       int  `json:"stop_after_events,omitempty"`
	CheckpointEvery int  `json:"checkpoint_every,omitempty"`
}

type ArbRun struct {
	RunID       string            `json:"runId"`
	Status      string            `json:"status"`
	Applied     int               `json:"appliedEvents"`
	EventCursor string            `json:"eventCursor,omitempty"`
	PrefixHash  string            `json:"checkpointHash,omitempty"`
	Report      *engine.ArbReport `json:"report,omitempty"`
	Revision    int               `json:"-"`
}

type ArbRunSummary struct {
	RunID       string  `json:"runId"`
	Status      string  `json:"status"`
	EventCursor string  `json:"eventCursor"`
	OutcomeID   *string `json:"outcomeId,omitempty"`
}

type ArbFillPage struct {
	Items []engine.ArbFill `json:"items"`
	Next  *int             `json:"nextCursor"`
}

type ArbStressResult struct {
	Scenario engine.ArbStress  `json:"scenario"`
	Outcome  *engine.ArbReport `json:"outcome"`
	Delta    *decimal.Decimal  `json:"netPnlDelta"`
}

type ArbComparison struct {
	Baseline  *engine.ArbReport `json:"baseline"`
	Scenarios []ArbStressResult `json:"scenarios"`
	Selected  *ArbStressResult  `json:"selectedScenario"`
	Next      *int              `json:"nextCursor"`
}

type CaptureInput struct {
	MaxBytes   int            `json:"maxBytes,omitempty"`
	Spot       *engine.Market `json:"spot,omitempty"`
	Derivative string         `json:"derivativeInstrumentId,omitempty"`
	DurationMS int64          `json:"maxDurationMs,omitempty"`
	MaxEvents  int            `json:"maxEvents,omitempty"`
	IntervalMS int64          `json:"intervalMs,omitempty"`
}

type CaptureResult struct {
	Dataset  ArbDataset `json:"dataset"`
	Stop     string     `json:"stopReason"`
	Warnings []string   `json:"warnings"`
}
