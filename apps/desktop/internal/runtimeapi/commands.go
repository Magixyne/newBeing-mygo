package runtimeapi

import (
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

const (
	Workspace           Command[Empty, model.WorkspaceView]                     = "workspace"
	SavePreferences     Command[model.Preferences, Empty]                       = "preferences-save"
	Activity            Command[Empty, model.WorkspaceActivity]                 = "workspace-activity"
	LoadMarket          Command[MarketRequest, model.MarketView]                = "market-load"
	SearchMarket        Command[MarketSearch, []string]                         = "market-search"
	Depth               Command[engine.Market, model.MarketDepth]               = "market-depth"
	EditWatchlist       Command[WatchlistEdit, []string]                        = "watchlist-edit"
	FindContracts       Command[ContractQuery, model.ContractSearch]            = "contracts-search"
	LoadContract        Command[engine.Instrument, model.ContractView]          = "contract-load"
	OpenContractAccount Command[ContractAccountRequest, engine.ContractAccount] = "contract-account-open"
	ExecuteContract     Command[ContractOrderRequest, model.ContractExecution]  = "contract-confirm"
	Accounts            Command[Empty, model.AccountView]                       = "accounts"
	OpenSpot            Command[SpotAccountRequest, engine.SpotAccount]         = "spot-open"
	PrepareSpot         Command[PrepareSpotRequest, model.PaperPreview]         = "spot-prepare"
	ConfirmSpot         Command[ID, model.SpotExecution]                        = "spot-confirm"
	ConfirmSpotReceipt  Command[ID, model.PaperPreview]                         = "spot-confirm-receipt"
	DismissSpot         Command[ID, Empty]                                      = "spot-dismiss"
	BeginReplay         Command[ReplayStart, engine.Replay]                     = "replay-start"
	ChangeReplay        Command[ReplayChange, engine.Replay]                    = "replay-change"
	SaveDraft           Command[model.StrategyDraft, model.StrategyDraft]       = "draft-save"
	Drafts              Command[Empty, []model.StrategyDraft]                   = "drafts"

	Backtests         Command[Empty, []engine.Result]                     = "backtests"
	BacktestResult    Command[ID, engine.Result]                          = "backtest-result"
	CandleDataset     Command[ID, model.Dataset]                          = "candle-dataset"
	RunBacktest       Command[BacktestRequest, engine.Result]             = "backtest-run"
	RerunBacktest     Command[ID, engine.Result]                          = "backtest-rerun"
	RunSweep          Command[SweepRequest, engine.SweepResult]           = "sweep-run"
	Evaluate          Command[engine.HoldoutInput, engine.HoldoutResult]  = "holdout-run"
	EvaluationHistory Command[EvaluationQuery, []model.EvaluationSummary] = "evaluation-history"

	AlphaLab            Command[Empty, model.AlphaLabView]                     = "alpha-lab"
	ImportAlpha         Upload[model.AlphaDatasetSummary]                      = "alpha-import"
	CaptureAlpha        Command[model.AlphaCapture, model.AlphaDatasetSummary] = "alpha-capture"
	RunAlpha            Command[engine.AlphaInput, model.AlphaReview]          = "alpha-run"
	ReviewAlpha         Command[ID, model.AlphaReview]                         = "alpha-review"
	AdmitAlpha          Command[AlphaAdmission, model.AlphaPoolEntry]          = "alpha-admit"
	RecordAlphaFeedback Command[AlphaFeedbackRequest, model.AlphaPoolEntry]    = "alpha-feedback"

	ArbitrageLab     Command[Empty, model.ArbitrageLabView]               = "arbitrage-lab"
	ImportArbitrage  Upload[model.ArbDataset]                             = "arbitrage-import"
	CaptureArbitrage Command[model.CaptureInput, model.CaptureResult]     = "arbitrage-capture"
	ArbOpportunities Command[OpportunityRequest, model.OpportunityReport] = "arbitrage-opportunities"
	DraftArbitrage   Command[ArbDraftRequest, engine.ArbDraft]            = "arbitrage-draft"
	FreezeArbitrage  Command[engine.ArbDraft, engine.ArbSpec]             = "arbitrage-freeze"
	RunArbitrage     Command[ArbRunRequest, model.ArbRun]                 = "arbitrage-run"
	ArbRun           Command[ID, model.ArbRun]                            = "arbitrage-result"
	ArbFills         Command[Page, model.ArbFillPage]                     = "arbitrage-fills"
	ArbComparison    Command[Page, model.ArbComparison]                   = "arbitrage-comparison"
	StressArbitrage  Command[ArbStressRequest, model.ArbStressResult]     = "arbitrage-stress"
)

type ID struct {
	ID string `json:"id"`
}

type Page struct {
	ID     string `json:"id"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

type MarketRequest struct {
	Market     engine.Market `json:"market"`
	SameMarket bool          `json:"same_market"`
}

type MarketSearch struct {
	Exchange string `json:"exchange"`
	Query    string `json:"query"`
}

type WatchlistEdit struct {
	Exchange string `json:"exchange"`
	Symbol   string `json:"symbol"`
	Action   string `json:"action"`
}

type ContractQuery struct {
	Kind  string `json:"kind"`
	Query string `json:"query"`
}

type ContractAccountRequest struct {
	Venue   string          `json:"venue"`
	Settle  string          `json:"settle"`
	Capital decimal.Decimal `json:"capital"`
}

type ContractOrderRequest struct {
	Order          engine.ContractOrder `json:"order"`
	ExpectedSettle string               `json:"expected_settle"`
}

type SpotAccountRequest struct {
	Exchange string `json:"exchange"`
	Quote    string `json:"quote"`
}

type PrepareSpotRequest struct {
	Market     engine.Market    `json:"market"`
	Side       string           `json:"side"`
	Quantity   decimal.Decimal  `json:"quantity"`
	Protection *decimal.Decimal `json:"protection,omitempty"`
}

type ReplayStart struct {
	Market engine.Market `json:"market"`
	Cutoff time.Time     `json:"cutoff"`
}

type ReplayChange struct {
	ID       string              `json:"id"`
	Revision int                 `json:"revision"`
	Command  model.ReplayCommand `json:"command"`
}

type BacktestRequest struct {
	Market     engine.Market      `json:"market"`
	Strategy   string             `json:"strategy"`
	Parameters engine.Parameters  `json:"parameters"`
	Config     engine.Config      `json:"config"`
	Window     model.CandleWindow `json:"window"`
	Sample     *model.Dataset     `json:"sample,omitempty"`
}

type SweepRequest struct {
	ResultID string            `json:"result_id"`
	Sweep    engine.SweepInput `json:"sweep"`
}

type EvaluationQuery struct {
	DatasetID string `json:"dataset_id"`
	Strategy  string `json:"strategy"`
}

type AlphaAdmission struct {
	ID         string `json:"run_id"`
	Hypothesis string `json:"hypothesis"`
}

type AlphaFeedbackRequest struct {
	ID       string              `json:"run_id"`
	Feedback model.AlphaFeedback `json:"feedback"`
}

type OpportunityRequest struct {
	Dataset string           `json:"dataset_id"`
	BuyFee  *decimal.Decimal `json:"buy_fee,omitempty"`
	SellFee *decimal.Decimal `json:"sell_fee,omitempty"`
}

type ArbDraftRequest struct {
	Dataset     string             `json:"dataset_id"`
	Opportunity engine.Opportunity `json:"opportunity"`
}

type ArbRunRequest struct {
	ID      string              `json:"spec_id"`
	Options model.ArbRunOptions `json:"options"`
}

type ArbStressRequest struct {
	ID       string           `json:"spec_id"`
	Scenario engine.ArbStress `json:"scenario"`
}
