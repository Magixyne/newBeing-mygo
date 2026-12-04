package model

import (
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

type Dataset struct {
	engine.Market
	History History `json:"history"`
}

type CandleWindow struct {
	Count     int
	Start     time.Time
	End       time.Time
	DatasetID string
}

type StrategyDraft struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Source      string         `json:"source"`
	Parameters  map[string]any `json:"parameters"`
	Revision    int            `json:"revision"`
	Updated     int64          `json:"updatedAt"`
	Executable  bool           `json:"executable"`
}

type EvaluationSummary struct {
	ID      string   `json:"id"`
	Mode    string   `json:"mode"`
	Created int64    `json:"createdAt"`
	Train   *float64 `json:"trainReturn"`
	Test    *float64 `json:"testReturn"`
}
