package model

import (
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

type WorkspaceView struct {
	Market      engine.Market  `json:"market"`
	Replay      *engine.Replay `json:"replay,omitempty"`
	Preferences Preferences    `json:"preferences"`
}

type WorkspaceActivity struct {
	ReplayID       string     `json:"replay_id,omitempty"`
	ReplayRevision int        `json:"replay_revision,omitempty"`
	Navigation     Navigation `json:"navigation"`
}

type MarketView struct {
	Dataset   *Dataset            `json:"dataset,omitempty"`
	Quote     *Quote              `json:"quote,omitempty"`
	Watchlist []string            `json:"watchlist"`
	Account   *engine.SpotAccount `json:"account,omitempty"`
	Warnings  []string            `json:"warnings,omitempty"`
}

type MarketDepth struct {
	Book       engine.EventPayload `json:"book"`
	Trades     []TradePrint        `json:"trades"`
	ReceivedAt time.Time           `json:"received_at"`
	Warnings   []string            `json:"warnings,omitempty"`
}

type ContractSearch struct {
	Instruments []engine.Instrument `json:"instruments"`
	Warning     string              `json:"warning,omitempty"`
}

type ContractView struct {
	History  *History                `json:"history,omitempty"`
	Quote    *engine.ContractQuote   `json:"quote,omitempty"`
	Account  *engine.ContractAccount `json:"account,omitempty"`
	Warnings []string                `json:"warnings,omitempty"`
}

type ContractExecution struct {
	Quote   engine.ContractQuote   `json:"quote"`
	Account engine.ContractAccount `json:"account"`
	Fill    engine.ContractFill    `json:"fill"`
}

type AccountView struct {
	Accounts Accounts       `json:"accounts"`
	Previews []PaperPreview `json:"previews"`
}

type SpotExecution struct {
	Preview PaperPreview       `json:"preview"`
	Account engine.SpotAccount `json:"account"`
}

type AlphaLabView struct {
	Datasets []AlphaDatasetSummary `json:"datasets"`
	Runs     []AlphaRunSummary     `json:"runs"`
	Pool     []AlphaPoolEntry      `json:"pool"`
}

type ArbitrageLabView struct {
	Datasets []ArbDataset     `json:"datasets"`
	Specs    []engine.ArbSpec `json:"specs"`
}
