package workstation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func (s Service) Workspace(ctx context.Context) (model.WorkspaceView, error) {
	var view model.WorkspaceView
	var err error
	if view.Market, err = s.DB.Market(ctx); err != nil {
		return view, err
	}
	if view.Preferences, err = s.DB.Preferences(ctx); err != nil {
		return view, err
	}
	view.Replay, err = s.DB.ActiveReplay(ctx)
	return view, err
}

func (s Service) LoadMarket(ctx context.Context, m engine.Market, sameMarket bool) (model.MarketView, error) {
	if err := model.ValidateMarket(m); err != nil {
		return model.MarketView{}, err
	}
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.MarketView{}, err
	}
	type candles struct {
		sample model.Dataset
		err    error
	}
	completed := make(chan candles, 1)
	go func() {
		sample, err := s.History(ctx, m, 280)
		completed <- candles{sample, err}
	}()
	watch, watchErr := s.DB.Watchlist(ctx, m.Exchange)
	_, settle, _ := strings.Cut(m.Symbol, "/")
	account, accountErr := s.DB.SharedSpot(ctx, m.Exchange, settle)
	quote, quoteErr := s.Feed.Quote(ctx, m)
	history := <-completed
	if err := ctx.Err(); err != nil {
		return model.MarketView{}, err
	}
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.MarketView{}, err
	}
	if history.err != nil && quoteErr != nil && !sameMarket {
		return model.MarketView{}, fmt.Errorf("could not apply %s on %s: %w", m.Symbol, m.Exchange, errors.Join(history.err, quoteErr))
	}
	if err := s.DB.SetMarket(ctx, m); err != nil {
		return model.MarketView{}, err
	}
	view := model.MarketView{Watchlist: watch, Account: account, Warnings: serviceWarnings(history.err, quoteErr, watchErr, accountErr)}
	if history.err == nil {
		view.Dataset = &history.sample
	}
	if quoteErr == nil {
		view.Quote = &quote
	}
	return view, nil
}

func (s Service) SearchMarket(ctx context.Context, exchange, query string) ([]string, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	feed, ok := s.Feed.(interface {
		SearchSpot(context.Context, string, string) ([]string, error)
	})
	if !ok {
		return nil, errors.New("market discovery unavailable")
	}
	out, err := feed.SearchSpot(ctx, exchange, query)
	if err != nil {
		return nil, err
	}
	return out, s.DB.LiveAllowed(ctx)
}

func (s Service) MarketDepth(ctx context.Context, m engine.Market) (model.MarketDepth, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.MarketDepth{}, err
	}
	feed, ok := s.Feed.(interface {
		SpotDepth(context.Context, engine.Market) (engine.EventPayload, error)
		RecentTrades(context.Context, engine.Market) ([]model.TradePrint, error)
	})
	if !ok {
		return model.MarketDepth{}, errors.New("market depth unavailable")
	}
	depth, depthErr := feed.SpotDepth(ctx, m)
	stamp := time.Now()
	trades, tradeErr := feed.RecentTrades(ctx, m)
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.MarketDepth{}, err
	}
	view := model.MarketDepth{Book: depth, Trades: trades, Warnings: serviceWarnings(depthErr, tradeErr)}
	if depthErr == nil {
		view.ReceivedAt = stamp
	}
	return view, nil
}

func (s Service) FindContracts(ctx context.Context, kind, query string) (model.ContractSearch, error) {
	f, err := s.Contracts(ctx)
	if err != nil {
		return model.ContractSearch{}, err
	}
	instruments, partial := f.Instruments(ctx, kind, query)
	out := model.ContractSearch{Instruments: instruments}
	if partial != nil {
		out.Warning = partial.Error()
	}
	return out, s.DB.LiveAllowed(ctx)
}

func (s Service) LoadContract(ctx context.Context, i engine.Instrument) (model.ContractView, error) {
	f, err := s.Contracts(ctx)
	if err != nil {
		return model.ContractView{}, err
	}
	type candles struct {
		history *model.History
		err     error
	}
	completed := make(chan candles, 1)
	go func() {
		if i.Kind == "option" {
			completed <- candles{}
			return
		}
		h, err := f.ContractHistory(ctx, i)
		if err != nil {
			completed <- candles{err: err}
			return
		}
		completed <- candles{history: &h}
	}()
	q, quoteErr := f.ContractQuote(ctx, i)
	account, accountErr := s.DB.ContractAccount(ctx, i.Venue, i.Settle)
	history := <-completed
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.ContractView{}, err
	}
	view := model.ContractView{History: history.history, Account: account, Warnings: serviceWarnings(history.err, quoteErr, accountErr)}
	if quoteErr == nil {
		view.Quote = &q
	}
	return view, nil
}

func (s Service) ExecuteContract(ctx context.Context, order engine.ContractOrder, expectedSettle string) (model.ContractExecution, error) {
	f, err := s.Contracts(ctx)
	if err != nil {
		return model.ContractExecution{}, err
	}
	current, err := f.Instrument(ctx, order.InstrumentID)
	if err != nil {
		return model.ContractExecution{}, err
	}
	if current.Settle != expectedSettle {
		return model.ContractExecution{}, errors.New("settlement currency changed; reload the instrument")
	}
	q, err := f.ContractQuote(ctx, current)
	if err != nil {
		return model.ContractExecution{}, err
	}
	account, fill, err := s.DB.ContractFill(ctx, current, q, order)
	return model.ContractExecution{Quote: q, Account: account, Fill: fill}, err
}

func (s Service) AccountView(ctx context.Context) (model.AccountView, error) {
	accounts, err := s.DB.Accounts(ctx)
	if err != nil {
		return model.AccountView{}, err
	}
	previews, err := s.DB.Previews(ctx)
	return model.AccountView{Accounts: accounts, Previews: previews}, err
}

func (s Service) ConfirmOrder(ctx context.Context, id string) (model.SpotExecution, error) {
	_, quote, err := s.confirmationQuote(ctx, id)
	if err != nil {
		return model.SpotExecution{}, err
	}
	preview, account, err := s.DB.ConfirmPreview(ctx, id, quote)
	return model.SpotExecution{Preview: preview, Account: account}, err
}

func (s Service) ConfirmOrderReceipt(ctx context.Context, id string) (model.PaperPreview, error) {
	preview, quote, err := s.confirmationQuote(ctx, id)
	if err != nil || preview.Status == "confirmed" {
		return preview, err
	}
	return s.DB.ConfirmPreviewReceipt(ctx, id, quote)
}

func (s Service) confirmationQuote(ctx context.Context, id string) (model.PaperPreview, model.Quote, error) {
	p, err := s.DB.Preview(ctx, id)
	if err != nil {
		return model.PaperPreview{}, model.Quote{}, err
	}
	quote := model.Quote{Market: p.Market}
	if p.Status != "confirmed" {
		quote, err = s.Feed.Quote(ctx, p.Market)
		if err != nil {
			return model.PaperPreview{}, model.Quote{}, err
		}
	}
	return p, quote, nil
}

func (s Service) AlphaLab(ctx context.Context) (model.AlphaLabView, error) {
	datasets, err := s.DB.AlphaDatasets(ctx)
	if err != nil {
		return model.AlphaLabView{}, err
	}
	runs, err := s.DB.AlphaRuns(ctx)
	if err != nil {
		return model.AlphaLabView{}, err
	}
	pool, err := s.DB.AlphaPool(ctx)
	return model.AlphaLabView{Datasets: datasets, Runs: runs, Pool: pool}, err
}

func (s Service) ArbitrageLab(ctx context.Context) (model.ArbitrageLabView, error) {
	datasets, err := s.DB.ArbDatasets(ctx)
	if err != nil {
		return model.ArbitrageLabView{}, err
	}
	specs, err := s.DB.ArbBaselines(ctx)
	return model.ArbitrageLabView{Datasets: datasets, Specs: specs}, err
}

func (s Service) DraftArbitrage(ctx context.Context, dataset string, opportunity engine.Opportunity) (engine.ArbDraft, error) {
	meta, _, err := s.DB.ArbDataset(ctx, dataset)
	if err != nil {
		return engine.ArbDraft{}, err
	}
	if len(meta.Quality.Provenance) == 0 || opportunity.Executable.Sign() <= 0 {
		return engine.ArbDraft{}, errors.New("the opportunity requires recorded provenance and executable size")
	}
	d := engine.ArbDraft{
		Hypothesis: "Test whether the recorded cross-venue spread survives independent fills and explicit costs.",
		DatasetID:  dataset, Execution: engine.ArbExecution{ID: "event-book-queue", Version: "2", Queue: "trade-through"},
		Policy:   engine.ArbPolicy{FailurePolicy: "hold-and-flag", MaxExposure: opportunity.Executable, MaxNakedMS: 30_000, CountPending: true},
		Terminal: "leave-open", Evidence: engine.ArbEvidence{Dataset: meta.Quality.Provenance[0], Instruments: "observed", Funding: "missing", FX: "observed", Depth: "observed"},
		Conditions: []engine.ArbCondition{{Code: "nonpositive-net", Description: "Net result is nonpositive", Metric: "netPnl", Comparator: "<=", Threshold: decimal.Zero}},
	}
	if !meta.Quality.HasDepth {
		d.Evidence.Depth = "missing"
	}
	if meta.Quality.Funding > 0 {
		d.Evidence.Funding = "observed"
	}
	for _, leg := range []struct {
		evidence engine.OpportunityLeg
		side     string
	}{{opportunity.Buy, "buy"}, {opportunity.Sell, "sell"}} {
		rules, err := s.DB.ArbRules(ctx, leg.evidence.Instrument)
		if err != nil {
			return engine.ArbDraft{}, err
		}
		var rule engine.InstrumentRule
		for _, published := range rules {
			if engine.RuleVisible(published.Rule, meta.StartAt) {
				rule = published.Rule
				break
			}
		}
		if rule.Key == "" {
			return engine.ArbDraft{}, fmt.Errorf("no rule visible at the sample start for %s", leg.evidence.Instrument)
		}
		step := rule.QuantityStep
		if step.IsZero() {
			step = decimal.New(1, -12)
		}
		lots, _ := opportunity.Executable.QuoRem(rule.Multiplier.Mul(step), 0)
		qty := lots.Mul(step)
		d.InstrumentKeys = append(d.InstrumentKeys, rule.Key)
		d.Legs = append(d.Legs, engine.ArbLeg{ID: leg.side, Account: rule.Venue, Instrument: rule.Key, Side: leg.side, Quantity: qty, OrderType: "market"})
		capital := engine.ArbCapital{Account: rule.Venue, Venue: rule.Venue, Currency: rule.Settle, Amount: decimal.NewFromInt(10_000)}
		if leg.side == "sell" && rule.MarketType == "spot" {
			capital.Inventory = []engine.ArbInventory{{Instrument: rule.Key, Quantity: qty, Basis: leg.evidence.Price}}
		}
		d.Capital = append(d.Capital, capital)
	}
	return d, s.DB.LiveAllowed(ctx)
}

func serviceWarnings(errs ...error) []string {
	var warnings []string
	for _, err := range errs {
		if err != nil {
			warnings = append(warnings, err.Error())
		}
	}
	return warnings
}
