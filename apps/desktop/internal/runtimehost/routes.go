package runtimehost

import (
	"context"
	"net/http"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
)

func Control(s workstation.Service) http.Handler {
	mux := http.NewServeMux()
	bindWorkspace(mux, s)
	bindBacktest(mux, s)
	bindExperiments(mux, s)
	return mux
}

func bindWorkspace(mux *http.ServeMux, s workstation.Service) {
	bindView(mux, api.Workspace, s.Workspace)
	bindView(mux, api.Activity, s.DB.Activity)
	api.Bind(mux, api.SavePreferences, func(ctx context.Context, in model.Preferences) (api.Empty, error) {
		return api.Empty{}, s.DB.SavePreferences(ctx, in)
	})
	api.Bind(mux, api.LoadMarket, func(ctx context.Context, in api.MarketRequest) (model.MarketView, error) {
		return s.LoadMarket(ctx, in.Market, in.SameMarket)
	})
	api.Bind(mux, api.SearchMarket, func(ctx context.Context, in api.MarketSearch) ([]string, error) {
		return s.SearchMarket(ctx, in.Exchange, in.Query)
	})
	api.Bind(mux, api.Depth, s.MarketDepth)
	api.Bind(mux, api.EditWatchlist, func(ctx context.Context, in api.WatchlistEdit) ([]string, error) {
		return s.DB.EditWatchlist(ctx, in.Exchange, in.Symbol, in.Action)
	})
	api.Bind(mux, api.FindContracts, func(ctx context.Context, in api.ContractQuery) (model.ContractSearch, error) {
		return s.FindContracts(ctx, in.Kind, in.Query)
	})
	api.Bind(mux, api.LoadContract, s.LoadContract)
	api.Bind(mux, api.OpenContractAccount, func(ctx context.Context, in api.ContractAccountRequest) (engine.ContractAccount, error) {
		return s.DB.OpenContractAccount(ctx, in.Venue, in.Settle, in.Capital)
	})
	api.Bind(mux, api.ExecuteContract, func(ctx context.Context, in api.ContractOrderRequest) (model.ContractExecution, error) {
		return s.ExecuteContract(ctx, in.Order, in.ExpectedSettle)
	})
	bindView(mux, api.Accounts, s.AccountView)
	api.Bind(mux, api.OpenSpot, func(ctx context.Context, in api.SpotAccountRequest) (engine.SpotAccount, error) {
		return s.DB.OpenSharedSpot(ctx, in.Exchange, in.Quote)
	})
	api.Bind(mux, api.PrepareSpot, func(ctx context.Context, in api.PrepareSpotRequest) (model.PaperPreview, error) {
		return s.PrepareOrder(ctx, in.Market, in.Side, in.Quantity, in.Protection)
	})
	bindID(mux, api.ConfirmSpot, s.ConfirmOrder)
	api.Bind(mux, api.DismissSpot, func(ctx context.Context, in api.ID) (api.Empty, error) {
		return api.Empty{}, s.DB.DismissPreview(ctx, in.ID)
	})
	api.Bind(mux, api.BeginReplay, func(ctx context.Context, in api.ReplayStart) (engine.Replay, error) {
		return s.BeginReplay(ctx, in.Market, in.Cutoff)
	})
	api.Bind(mux, api.ChangeReplay, func(ctx context.Context, in api.ReplayChange) (engine.Replay, error) {
		return s.DB.ReplayCommand(ctx, in.ID, in.Revision, in.Command)
	})
	api.Bind(mux, api.SaveDraft, s.DB.SaveDraft)
	bindView(mux, api.Drafts, s.DB.Drafts)
}

func bindBacktest(mux *http.ServeMux, s workstation.Service) {
	bindView(mux, api.Backtests, s.DB.Results)
	bindID(mux, api.BacktestResult, s.DB.Result)
	bindID(mux, api.CandleDataset, s.DB.ResearchDataset)
	api.Bind(mux, api.RunBacktest, func(ctx context.Context, in api.BacktestRequest) (engine.Result, error) {
		if in.Sample != nil {
			return s.BacktestDataset(ctx, *in.Sample, in.Strategy, in.Parameters, in.Config)
		}
		return s.BacktestWindow(ctx, in.Market, in.Strategy, in.Parameters, in.Config, in.Window)
	})
	bindID(mux, api.RerunBacktest, func(ctx context.Context, id string) (engine.Result, error) {
		result, err := s.DB.Result(ctx, id)
		if err != nil {
			return engine.Result{}, err
		}
		return s.Rerun(ctx, result)
	})
	api.Bind(mux, api.RunSweep, func(ctx context.Context, in api.SweepRequest) (engine.SweepResult, error) {
		result, err := s.DB.Result(ctx, in.ResultID)
		if err != nil {
			return engine.SweepResult{}, err
		}
		return s.Sweep(ctx, result.Market, result.DatasetID, result.StrategyID, result.Parameters, result.Assumptions, in.Sweep, 0)
	})
	api.Bind(mux, api.Evaluate, s.Evaluate)
	api.Bind(mux, api.EvaluationHistory, func(ctx context.Context, in api.EvaluationQuery) ([]model.EvaluationSummary, error) {
		return s.DB.EvaluationHistory(ctx, in.DatasetID, in.Strategy)
	})
}

func bindExperiments(mux *http.ServeMux, s workstation.Service) {
	bindView(mux, api.AlphaLab, s.AlphaLab)
	api.BindUpload(mux, api.ImportAlpha, s.ImportAlphaDataset)
	api.Bind(mux, api.CaptureAlpha, s.CaptureAlphaDaily)
	api.Bind(mux, api.RunAlpha, s.RunAlpha)
	bindID(mux, api.ReviewAlpha, s.ReviewAlpha)
	api.Bind(mux, api.AdmitAlpha, func(ctx context.Context, in api.AlphaAdmission) (model.AlphaPoolEntry, error) {
		return s.AdmitAlpha(ctx, in.ID, in.Hypothesis)
	})
	api.Bind(mux, api.RecordAlphaFeedback, func(ctx context.Context, in api.AlphaFeedbackRequest) (model.AlphaPoolEntry, error) {
		return s.DB.RecordAlphaFeedback(ctx, in.ID, in.Feedback)
	})
	bindView(mux, api.ArbitrageLab, s.ArbitrageLab)
	api.BindUpload(mux, api.ImportArbitrage, s.ImportArbDataset)
	api.Bind(mux, api.CaptureArbitrage, s.CaptureArb)
	api.Bind(mux, api.ArbOpportunities, func(ctx context.Context, in api.OpportunityRequest) (model.OpportunityReport, error) {
		return s.ArbOpportunities(ctx, in.Dataset, in.BuyFee, in.SellFee)
	})
	api.Bind(mux, api.DraftArbitrage, func(ctx context.Context, in api.ArbDraftRequest) (engine.ArbDraft, error) {
		return s.DraftArbitrage(ctx, in.Dataset, in.Opportunity)
	})
	api.Bind(mux, api.FreezeArbitrage, s.FreezeArb)
	api.Bind(mux, api.RunArbitrage, func(ctx context.Context, in api.ArbRunRequest) (model.ArbRun, error) {
		return s.RunArb(ctx, in.ID, in.Options)
	})
	bindID(mux, api.ArbRun, s.DB.ArbRun)
	api.Bind(mux, api.ArbFills, func(ctx context.Context, in api.Page) (model.ArbFillPage, error) {
		return s.DB.ArbFills(ctx, in.ID, in.Offset, in.Limit)
	})
	api.Bind(mux, api.ArbComparison, func(ctx context.Context, in api.Page) (model.ArbComparison, error) {
		return s.DB.ArbComparison(ctx, in.ID, in.Offset, in.Limit)
	})
	api.Bind(mux, api.StressArbitrage, func(ctx context.Context, in api.ArbStressRequest) (model.ArbStressResult, error) {
		return s.RunArbStress(ctx, in.ID, in.Scenario)
	})
}

func bindView[O any](mux *http.ServeMux, command api.Command[api.Empty, O], read func(context.Context) (O, error)) {
	api.Bind(mux, command, func(ctx context.Context, _ api.Empty) (O, error) { return read(ctx) })
}

func bindID[O any](mux *http.ServeMux, command api.Command[api.ID, O], read func(context.Context, string) (O, error)) {
	api.Bind(mux, command, func(ctx context.Context, in api.ID) (O, error) { return read(ctx, in.ID) })
}
