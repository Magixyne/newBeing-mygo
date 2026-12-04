package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/shopspring/decimal"
)

var (
	canvas = ui.RGB(9, 10, 12)
	panel  = ui.RGB(18, 20, 23)
	raised = ui.RGB(31, 35, 42)
	border = ui.RGB(44, 50, 59)
	ink    = ui.RGB(226, 232, 240)
	muted  = ui.RGB(148, 163, 184)
	cyan   = ui.RGB(56, 189, 248)
	amber  = ui.RGB(245, 158, 11)
	green  = ui.RGB(16, 185, 129)
	red    = ui.RGB(244, 63, 94)
)

var theme = func() ui.Theme {
	t := *ui.DarkTheme()
	t.Background, t.Surface, t.SurfaceHover, t.SurfacePressed = canvas, raised, border, panel
	t.Text, t.TextMuted, t.Border = ink, muted, border
	t.Accent, t.AccentHover, t.AccentPressed = cyan, ui.RGB(125, 211, 252), ui.RGB(14, 165, 233)
	t.AccentText, t.InactiveAccent, t.Focus = canvas, cyan, cyan
	t.Warning, t.Success, t.Danger = amber, green, red
	t.Radius, t.FontSize = 2, 13
	return t
}()

const (
	markets      = "Markets"
	research     = "Research"
	replayView   = "Replay"
	derivatives  = "Derivatives"
	cutoffLayout = "2006-01-02 15:04"
)

const arbitrage = "Arbitrage"

type desktop struct {
	marketTools                                     marketTools
	chartMemo                                       overlayMemo
	chartOffset                                     int
	chartDrag                                       float32
	sma20, sma50, ema20, bb, volume, indicatorsOpen bool

	window                    *mygo.Window
	previews                  []model.PaperPreview
	ticketPreview             *model.PaperPreview
	prefs                     model.Preferences
	watch                     watchView
	shared                    sharedView
	ai                        aiView
	inspectorTab              string
	settingsOpen, aiOpen      bool
	accountsOpen              bool
	accounts                  model.Accounts
	cancelWork                func()
	announced                 string
	navigationSeen            string
	playing                   bool
	playSequence              int
	playSpeed                 string
	journalNotes, journalTags string

	opportunities                             opportunityView
	contracts                                 contractView
	sweep                                     sweepView
	alpha                                     alphaView
	ctx                                       context.Context
	runtime                                   *api.Client
	invalidate                                func()
	tab                                       string
	market                                    engine.Market
	pair, exchange, timeframe                 string
	dataset                                   model.Dataset
	quote                                     *model.Quote
	replay                                    *engine.Replay
	exhausted                                 bool
	strategy                                  string
	strategies                                []engine.Strategy
	parameters                                map[string]*string
	reversal                                  bool
	capital, allocation, fee, slippage        string
	stopLoss, takeProfit                      string
	researchRange, researchAdvanced           bool
	researchSample                            *model.Dataset
	compactPane                               int
	strategyDrafts                            map[string]map[string]*string
	lastMomentumReversal                      bool
	researchCount, researchStart, researchEnd string
	cutoff, qty, orderType, orderPrice        string
	replayStop, replayTarget                  string
	results                                   []engine.Result
	result                                    *engine.Result
	resultSample                              *model.Dataset
	comparisonID                              string
	showTrades                                bool
	researchTrades                            ui.ListState
	zoom                                      string
	busy                                      bool
	status                                    string
	statusError                               bool
}

func newDesktop(ctx context.Context, runtime *api.Client) *desktop {
	a := &desktop{
		ctx: ctx, runtime: runtime, tab: research, compactPane: 1, prefs: model.Preferences{Inspector: 310, Watchlist: 188}, watch: watchView{show: true}, volume: true, inspectorTab: "Ticket", pair: "BTC/USDT", exchange: "binance", timeframe: "15m",
		capital: "10000", allocation: "20", fee: "0.10", slippage: "0.05", researchCount: "280",
		playSpeed: "1×", orderType: "market", zoom: "80", strategies: engine.Strategies(), status: "Opening workspace…",
	}
	a.strategyDrafts = map[string]map[string]*string{}
	a.selectStrategy(a.strategies[0].ID)
	a.contracts = newContractView()
	a.sweep = newSweepView()
	a.alpha = newAlphaView()
	a.alpha.mode = alphaResearchMode
	a.opportunities.mode, a.opportunities.duration = "Evidence", "8"
	a.shared.side = "buy"
	a.ai.expression = "close / ts_delay(close, 5) - 1"
	a.resetCutoff()
	return a
}

func (a *desktop) resetCutoff() {
	a.cutoff = time.Now().UTC().Add(-48 * model.Interval(a.timeframe)).Format(cutoffLayout)
}

func (a *desktop) selectStrategy(id string) {
	if a.strategy == "momentum-reversal" {
		a.lastMomentumReversal = a.reversal
	}
	a.strategy = id
	a.reversal = id == "momentum-reversal" && a.lastMomentumReversal
	if cached, ok := a.strategyDrafts[id]; ok {
		a.parameters = cached
		return
	}
	a.parameters = make(map[string]*string)
	for _, strategy := range a.strategies {
		if strategy.ID != id {
			continue
		}
		for key, value := range strategy.Default {
			if n, ok := value.(float64); ok {
				input := strconv.FormatFloat(n, 'f', -1, 64)
				a.parameters[key] = &input
			}
		}
		break
	}
	a.strategyDrafts[id] = a.parameters
}

type commit func()

func (a *desktop) work(label string, job func(context.Context) (commit, error)) {
	a.workFor(label, 50*time.Second, job)
}

func (a *desktop) workFor(label string, timeout time.Duration, job func(context.Context) (commit, error)) {
	if a.busy {
		return
	}
	a.busy, a.status, a.statusError = true, label, false
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	a.cancelWork = cancel
	go func() {
		defer cancel()
		apply, err := job(ctx)
		mygo.RunOnMain(func() {
			a.busy = false
			a.cancelWork = nil
			switch {
			case err != nil:
				a.status, a.statusError = err.Error(), true
				if errors.Is(err, context.Canceled) {
					a.status, a.statusError = "Cancelled", false
				}
				if a.playing {
					a.stopPlayback()
				}
			case apply != nil:
				a.status = ""
				apply()
			}
			if a.invalidate != nil {
				a.invalidate()
			}
		})
	}()
}

func (a *desktop) restore() {
	a.work("Loading local workspace…", func(ctx context.Context) (commit, error) {
		view, err := api.Workspace.Call(ctx, a.runtime, api.Empty{})
		if err != nil {
			return nil, err
		}
		m, active, prefs := view.Market, view.Replay, view.Preferences
		return func() {
			a.prefs = prefs
			if prefs.Language != "" {
				mygo.App.SetLocale(prefs.Language)
			}
			a.pair, a.exchange, a.timeframe = m.Symbol, m.Exchange, m.Timeframe
			a.resetCutoff()
			if active != nil {
				a.showReplay(active)
			} else {
				a.refreshResearch()
			}
		}, nil
	})
}

func (a *desktop) selection() engine.Market {
	symbol := strings.Replace(strings.ToUpper(strings.TrimSpace(a.pair)), "-", "/", 1)
	if symbol != "" && !strings.Contains(symbol, "/") {
		symbol += "/" + model.DefaultQuote(a.exchange)
	}
	return engine.Market{Symbol: symbol, Exchange: a.exchange, Timeframe: a.timeframe}
}

func (a *desktop) loadMarket() {
	m := a.selection()
	if err := model.ValidateMarket(m); err != nil {
		a.status, a.statusError = err.Error(), true
		return
	}
	previous := a.market
	a.work("Loading "+m.Symbol+" on "+m.Exchange+"…", func(ctx context.Context) (commit, error) {
		view, err := api.LoadMarket.Call(ctx, a.runtime, api.MarketRequest{Market: m, SameMarket: previous == m})
		if err != nil {
			return nil, err
		}
		return func() {
			if a.market != m {
				a.chartOffset = 0
				a.dataset, a.quote = model.Dataset{}, nil
				if a.market.Exchange != m.Exchange || a.market.Symbol != m.Symbol {
					a.ticketPreview = nil
					a.shared.quantity, a.shared.limit = "", ""
				}
			}
			a.market, a.pair = m, m.Symbol
			a.acceptWatchlist(m.Exchange, view.Watchlist)
			a.shared.account, a.quote = view.Account, view.Quote
			if view.Dataset != nil {
				a.dataset = *view.Dataset
				a.ai.factor = nil
			}
			if len(view.Warnings) != 0 {
				a.status, a.statusError = strings.Join(view.Warnings, " · "), true
				if view.Dataset == nil && len(a.dataset.History.Bars) > 0 {
					a.status = "Showing retained candles. " + a.status
				}
			}
		}, nil
	})
}

func (a *desktop) changeTab(tab string) {
	if tab == "" || tab == a.tab || a.busy || a.frozen() && tab != replayView {
		return
	}
	a.tab, a.status, a.statusError = tab, "", false
	a.compactPane = 0
	if tab == research || tab == replayView && !a.frozen() || tab == derivatives && a.contracts.active == nil {
		a.compactPane = 1
	}
	if tab == arbitrage {
		a.refreshArbitrage()
	}
	if tab == markets && (len(a.dataset.History.Bars) == 0 || a.market != a.selection()) {
		a.loadMarket()
	}
	if tab == research {
		a.refreshResearch()
	}
}

func (a *desktop) submitBacktest() {
	m := a.selection()
	c := engine.DefaultConfig()
	var err error
	if c.InitialCapital, err = parseRequired(a.capital, "capital", 1); err != nil {
		a.setError(err)
		return
	}
	for _, item := range []struct {
		raw, label string
		out        *float64
	}{
		{a.allocation, "allocation", &c.PositionFraction}, {a.fee, "fee", &c.FeeRate},
		{a.slippage, "slippage", &c.SlippageRate},
	} {
		if *item.out, err = parseRequired(item.raw, item.label, 100); err != nil {
			a.setError(err)
			return
		}
	}
	if c.StopLoss, err = parseOptional(a.stopLoss, "stop loss", 100); err != nil {
		a.setError(err)
		return
	}
	if c.TakeProfit, err = parseOptional(a.takeProfit, "take profit", 100); err != nil {
		a.setError(err)
		return
	}
	params := engine.Parameters{}
	for key, field := range a.parameters {
		value, err := parseRequired(*field, key, 1)
		if err != nil {
			a.setError(err)
			return
		}
		params[key] = value
	}
	if a.strategy == "momentum-reversal" {
		params["reversal"] = a.reversal
	}
	if fast, ok := params["fastPeriod"].(float64); ok {
		slow := params["slowPeriod"].(float64)
		if fast < 2 || slow > 500 || fast >= slow || fast != float64(int(fast)) || slow != float64(int(slow)) {
			a.setError(errors.New("SMA periods must be integers between 2 and 500 and fast must be below slow"))
			return
		}
	}
	id := a.strategy
	window := model.CandleWindow{}
	sample := a.researchSample
	if sample == nil {
		window, err = a.candleWindow()
	} else {
		m = sample.Market
	}
	if err != nil {
		a.setError(err)
		return
	}
	a.work("Running backtest with completed candles…", func(ctx context.Context) (commit, error) {
		result, err := api.RunBacktest.Call(ctx, a.runtime, api.BacktestRequest{
			Market: m, Strategy: id, Parameters: params, Config: c, Window: window, Sample: sample,
		})
		return a.showResult(result), err
	})
}

func (a *desktop) candleWindow() (model.CandleWindow, error) {
	var w model.CandleWindow
	var err error
	if a.researchRange {
		w.Start, err = time.Parse(cutoffLayout, strings.TrimSpace(a.researchStart))
		if err != nil {
			return w, errors.New("enter the start as YYYY-MM-DD HH:MM UTC")
		}
		w.End, err = time.Parse(cutoffLayout, strings.TrimSpace(a.researchEnd))
		if err != nil {
			return w, errors.New("enter the exclusive end as YYYY-MM-DD HH:MM UTC")
		}
		return w, nil
	}
	w.Count, err = strconv.Atoi(strings.TrimSpace(a.researchCount))
	if err != nil || w.Count < 2 || w.Count > model.MaxLatestBars {
		return w, fmt.Errorf("enter a whole number of candles from 2 to %d", model.MaxLatestBars)
	}
	return w, nil
}

func (a *desktop) showResult(result engine.Result) commit {
	return func() {
		a.selectResult(result)
		a.compactPane = 0
		a.results = append([]engine.Result{result}, a.results...)
	}
}

func (a *desktop) selectResult(result engine.Result) {
	a.result = &result
	a.resultSample = nil
	a.comparisonID, a.showTrades, a.researchTrades = "", false, ui.ListState{}
	a.sweep.history = nil
	if a.aiOpen {
		a.loadContextSample()
	}
}

func (a *desktop) restoreResult(result engine.Result) {
	if err := model.ValidateMarket(result.Market); err != nil {
		a.setError(err)
		return
	}
	a.exchange, a.pair, a.timeframe = result.Exchange, result.Symbol, result.Timeframe
	a.researchSample = nil
	a.compactPane = 1
	a.selectStrategy(result.StrategyID)
	for key, field := range a.parameters {
		if n, ok := result.Parameters[key].(float64); ok {
			*field = strconv.FormatFloat(n, 'f', -1, 64)
		}
	}
	a.reversal, _ = result.Parameters["reversal"].(bool)
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	c := result.Assumptions
	percent := func(v float64) string { return strconv.FormatFloat(v*100, 'f', 8, 64) }
	a.capital, a.allocation, a.fee, a.slippage = number(c.InitialCapital), percent(c.PositionFraction), percent(c.FeeRate), percent(c.SlippageRate)
	a.stopLoss, a.takeProfit = "", ""
	if c.StopLoss != nil {
		a.stopLoss = percent(*c.StopLoss)
	}
	if c.TakeProfit != nil {
		a.takeProfit = percent(*c.TakeProfit)
	}
	a.status, a.statusError = "Restored saved market and strategy settings. Rerun frozen dataset to reuse its exact candle sample.", false
}

func (a *desktop) runAgain() {
	id := a.result.ResultID
	a.work("Verifying saved run against its frozen candles…", func(ctx context.Context) (commit, error) {
		result, err := api.RerunBacktest.Call(ctx, a.runtime, api.ID{ID: id})
		return a.showResult(result), err
	})
}

func (a *desktop) setError(err error) {
	a.status, a.statusError = err.Error(), true
}

func (a *desktop) beginReplay() {
	t, err := time.Parse(cutoffLayout, strings.TrimSpace(a.cutoff))
	if err != nil || !t.Before(time.Now()) {
		a.setError(errors.New("enter a past UTC cutoff as YYYY-MM-DD HH:MM"))
		return
	}
	m := a.selection()
	a.work("Freezing completed historical candles…", func(ctx context.Context) (commit, error) {
		session, err := api.BeginReplay.Call(ctx, a.runtime, api.ReplayStart{Market: m, Cutoff: t})
		return func() { a.showReplay(&session) }, err
	})
}

func (a *desktop) showReplay(session *engine.Replay) {
	a.stopPlayback()
	a.tab, a.compactPane = replayView, 0
	a.dataset, a.result, a.results, a.quote = model.Dataset{}, nil, nil, nil
	a.replay, a.exhausted, a.researchSample, a.resultSample = session, false, nil, nil
	a.journalNotes, a.journalTags = session.Notes, strings.Join(session.Tags, ", ")
	a.chartOffset = 0
	a.contracts, a.sweep = newContractView(), newSweepView()
	a.alpha = newAlphaView()
	a.alpha.mode = alphaResearchMode
	a.opportunities = opportunityView{mode: "Evidence", duration: "8"}
	a.shared.account, a.ticketPreview = nil, nil
	a.accounts, a.accountsOpen, a.previews = model.Accounts{}, false, nil
	a.marketTools = marketTools{}
	a.ai.factor, a.ai.contextText = nil, ""
}

func (a *desktop) syncReplay(session *engine.Replay) {
	if session != nil && (!a.frozen() || a.replay.ID != session.ID) {
		a.showReplay(session)
		return
	}
	a.stopPlayback()
	a.replay, a.exhausted = session, false
	if session == nil {
		a.status = "Replay ended in another window"
	}
}

func (a *desktop) replayCommand(cmd model.ReplayCommand) {
	r := a.replay
	a.work("Updating Replay…", func(ctx context.Context) (commit, error) {
		current, err := api.ChangeReplay.Call(ctx, a.runtime, api.ReplayChange{ID: r.ID, Revision: r.Revision, Command: cmd})
		if errors.Is(err, model.ErrNoNext) {
			return func() { a.stopPlayback(); a.exhausted, a.status = true, err.Error() }, nil
		}
		if errors.Is(err, model.ErrConflict) {
			view, reloadErr := api.Workspace.Call(ctx, a.runtime, api.Empty{})
			return func() { a.syncReplay(view.Replay); a.status = err.Error() }, reloadErr
		}
		return func() {
			a.replay = &current
			a.status = "Replay updated"
			if current.Finished {
				a.stopPlayback()
			} else if a.playing && cmd.Action == "step" {
				a.scheduleStep()
			}
		}, err
	})
}

func (a *desktop) trade(side string) {
	raw := strings.TrimSpace(a.qty)
	qty, err := positiveDecimal(raw)
	if err != nil || qty.GreaterThan(decimal.NewFromInt(1_000_000)) || !qty.Equal(qty.Truncate(12)) {
		a.setError(errors.New("enter a positive quantity with up to 12 decimal places"))
		return
	}
	id := rand.Text()
	if a.tab == replayView && a.replay != nil && !a.replay.Finished {
		order := engine.ReplayOrder{ID: id, Side: side, Quantity: qty, Type: a.orderType}
		if a.orderType != "market" {
			if order.Price, err = parseOptional(a.orderPrice, "order price", 1); err != nil {
				a.setError(err)
				return
			}
		}
		if side == "buy" {
			if order.StopLoss, err = parseOptional(a.replayStop, "stop price", 1); err != nil {
				a.setError(err)
				return
			}
			if order.TakeProfit, err = parseOptional(a.replayTarget, "target price", 1); err != nil {
				a.setError(err)
				return
			}
		}
		a.replayCommand(model.ReplayCommand{Action: "order", Order: order})
		return
	}
}

func parseRequired(raw, label string, divisor float64) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || !engine.Finite(v) {
		return 0, fmt.Errorf("%s must be a finite number", label)
	}
	return v / divisor, nil
}

func parseOptional(raw, label string, divisor float64) (*float64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v, err := parseRequired(raw, label, divisor)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (a *desktop) view(c *ui.Context) {
	c.SetTheme(&theme)
	a.invalidate = c.Services().Invalidate
	width, _ := c.Size()
	ui.Column(c).Fill().Background(canvas).Children(func() {
		a.toolbar(c, width)
		ui.Box(c).Height(1).Background(border)
		if a.frozen() {
			a.replayTransport(c)
		} else {
			if a.tab != derivatives && (a.tab != research || a.alpha.mode != alphaResearchMode && a.researchSample == nil) {
				a.marketControls(c, width)
			}
			if a.tab == research {
				a.researchModeSelector(c)
			}
		}
		a.workspaceLayout(c, width)
		ui.Row(c).MinHeight(29).Padding(3, 15).Gap(8).AlignItems(ui.Center).Background(panel).Children(func() {
			color := muted
			if a.statusError {
				color = amber
			} else if a.status != "" {
				color = cyan
			}
			if a.busy {
				ui.Spinner(c).Size(14, 14).Label(tr(c, "Working"))
			}
			ui.Text(c, tr(c, a.status)).FontSize(12).TextColor(color).Role(ui.RoleStatus).Wrap().Grow(1)
			if a.cancelWork != nil {
				button(c, "Stop", false, false, a.cancelWork)
			}
		})
		a.announceStatus(c)
	})
}

func button(c *ui.Context, label string, primary, disabled bool, onClick func()) {
	control := ui.Button(c, tr(c, label))
	if primary && !disabled {
		// Keep the same native control and override its selected face.
		control.Background(cyan).TextColor(canvas).Bold()
	}
	if control.MinHeight(32).Disabled(disabled).Clicked() && !disabled {
		onClick()
	}
}

func (a *desktop) marketControls(c *ui.Context, width float32) {
	ui.Row(c).Gap(8).Padding(10, 16, 0).Children(func() {
		ui.Select(c, &a.exchange, model.Exchanges).Width(137).Label(tr(c, "Exchange")).Disabled(a.busy)
		if !slices.Contains(model.Timeframes(a.exchange), a.timeframe) {
			a.timeframe = "15m"
		}
		pair := ui.TextInput(c, &a.pair).Width(126).Label(tr(c, "Spot pair")).Placeholder("BTC / BTC-USDT").Disabled(a.busy)
		ui.Select(c, &a.timeframe, model.Timeframes(a.exchange)).Width(76).Label(tr(c, "Timeframe")).Disabled(a.busy)
		if a.tab == markets {
			dirty := a.selection() != a.market
			label := "Refresh market"
			if dirty {
				label = "Apply market"
			}
			if pair.Submitted() && !a.busy {
				a.loadMarket()
			}
			button(c, label, dirty, a.busy, a.loadMarket)
			a.marketSearch(c)
			if width >= 900 && dirty && a.market.Symbol != "" {
				button(c, "Reset selection", false, a.busy, func() {
					a.exchange, a.pair, a.timeframe = a.market.Exchange, a.market.Symbol, a.market.Timeframe
				})
			}
		}
	})
}

func (a *desktop) mainPanel(c *ui.Context, fill bool) {
	body := ui.Column(c).MinWidth(0).AlignItems(ui.Stretch).Padding(14).Gap(10).Background(panel).Border(1, border)
	if fill {
		body.Grow(1).MinHeight(0)
	}
	body.Children(func() {
		if a.tab == arbitrage {
			a.eventPanel(c, fill)
			return
		}
		if a.tab == derivatives {
			a.contractPanel(c, fill)
			return
		}
		if a.tab == research {
			if a.alpha.mode == alphaResearchMode {
				a.alphaReport(c, fill)
			} else {
				a.resultPanel(c, fill)
			}
			return
		}
		bars, m, source := a.dataset.History.Bars, a.dataset.Market, a.dataset.History.Source
		if a.tab == replayView {
			bars, m, source = nil, a.selection(), ""
			if a.replay != nil {
				bars, m, source = a.replay.Bars, a.replay.Market, a.replay.Source
			}
		}
		if m.Symbol == "" {
			m = a.selection()
		}
		ui.Text(c, m.Symbol+"  ·  "+m.Timeframe).FontSize(20).Bold()
		if len(bars) == 0 {
			label := "No completed candles loaded"
			if a.tab == replayView {
				label = "Freeze a historical window to start Replay"
			}
			ui.Text(c, label).TextColor(muted)
			return
		}
		ui.Text(c, source+"  ·  "+m.Exchange+"  ·  UTC").TextColor(muted)
		last := bars[len(bars)-1]
		ui.Row(c).AlignItems(ui.Center).Gap(14).Children(func() {
			ui.Text(c, formatPrice(last.Close)).FontSize(33).Bold()
			ui.Text(c, tr(c, "Last closed candle")+" · "+time.UnixMilli(last.Timestamp).UTC().Format("Jan 02 15:04")).Wrap().TextColor(muted)
			if a.tab == markets {
				ui.Spacer(c)
				button(c, "Research these candles", false, a.busy || a.selection() != a.market, func() {
					snapshot := a.dataset
					a.researchSample = &snapshot
					a.alpha.mode = 0
					a.changeTab(research)
				})
			}
		})
		ui.Text(c, fmt.Sprintf("O %s   H %s   L %s   C %s", formatPrice(last.Open), formatPrice(last.High), formatPrice(last.Low), formatPrice(last.Close))).FontSize(12).TextColor(muted)
		chart := ui.Box(c).Background(canvas).MinHeight(240).Clip()
		if fill {
			chart.Grow(1)
		} else {
			chart.Height(360)
		}
		up, down := a.directionColors()
		a.marketChart(c, chart, bars, up, down)
		ui.Row(c).Gap(8).Children(func() {
			ui.Text(c, fmt.Sprintf("%d completed bars", len(bars))).TextColor(muted)
			ui.Spacer(c)
			a.indicatorControls(c)
			if a.chartOffset > 0 {
				button(c, "Latest bar", false, false, func() { a.chartOffset = 0 })
			}
			ui.Select(c, &a.zoom, zoomValues).Width(85).Label(tr(c, "Visible bars"))
		})
	})
}

func (a *desktop) inspector(c *ui.Context) {
	ui.Column(c).Padding(14).Gap(9).Background(panel).Border(1, border).Children(func() {
		switch a.tab {
		case markets:
			a.marketInspector(c)
		case research:
			if a.alpha.mode == alphaResearchMode {
				a.alphaInspector(c)
			} else {
				a.researchInspector(c)
			}
		case replayView:
			a.replayInspector(c)
		case derivatives:
			a.contractInspector(c)
		case arbitrage:
			a.eventInspector(c)
		}
	})
}

func field(c *ui.Context, label string, value *string, disabled bool) {
	ui.Text(c, tr(c, label)).FontSize(12).TextColor(muted)
	ui.TextInput(c, value).Label(tr(c, label)).Disabled(disabled).MinHeight(30)
}

func (a *desktop) marketInspector(c *ui.Context) {
	a.inspectorSwitcher(c)
	switch a.inspectorTab {
	case "Depth":
		a.depthPanel(c)
		return
	}
	up, down := a.directionColors()
	ui.Text(c, tr(c, "Public quotes")).FontSize(16).Bold()
	if a.quote != nil {
		ui.Text(c, "Bid  "+a.quote.Bid.String()).TextColor(up)
		ui.Text(c, "Ask  "+a.quote.Ask.String()).TextColor(down)
		stamp := a.quote.FetchedAt.UTC().Format("15:04:05 UTC")
		if time.Since(a.quote.FreshnessTime()) > 10*time.Second {
			stamp += " · " + tr(c, "Retained quote")
		}
		ui.Text(c, stamp).TextColor(muted).FontSize(12)
		if a.quote.SourceAt != nil {
			ui.Text(c, "Venue time "+a.quote.SourceAt.UTC().Format("15:04:05 UTC")).TextColor(muted).FontSize(12)
		}
	} else {
		ui.Text(c, tr(c, "Quote unavailable")).TextColor(muted)
	}
	ui.Box(c).Height(1).Background(border)
	ui.Text(c, tr(c, "Spot Paper")).FontSize(16).Bold()
	a.sharedTicket(c)
}

func (a *desktop) walletView(c *ui.Context, wallet engine.Portfolio, pair string) {
	base, quote, _ := strings.Cut(pair, "/")
	ui.Text(c, "Cash  "+wallet.Quote.String()+" "+quote).Wrap()
	ui.Text(c, "Position  "+wallet.Base.String()+" "+base).Wrap()
	ui.Text(c, "Realized P&L  "+wallet.PnL.String()+" "+quote).TextColor(muted).Wrap()
}

func (a *desktop) ticketButtons(c *ui.Context, disabled bool) {
	ui.Row(c).Gap(8).Children(func() {
		button(c, "Paper buy", true, disabled, func() { a.trade("buy") })
		button(c, "Paper sell", false, disabled, func() { a.trade("sell") })
	})
}

func (a *desktop) researchInspector(c *ui.Context) {
	ui.Text(c, tr(c, "Backtest setup")).FontSize(18).Bold().Role(ui.RoleHeading)
	old := a.strategy
	names := make([]string, len(a.strategies))
	index := 0
	for i, strategy := range a.strategies {
		names[i] = tr(c, strategy.Name)
		if strategy.ID == old {
			index = i
		}
	}
	selected := names[index]
	ui.Select(c, &selected, names).Label(tr(c, "Built-in strategy")).Disabled(a.busy)
	if i := slices.Index(names, selected); i >= 0 && i != index {
		a.selectStrategy(a.strategies[i].ID)
	}
	descriptions := map[string]string{
		"sma-crossover":      "Holds a long position when the fast average is above the slow one.",
		"rsi-mean-reversion": "Enters when RSI is oversold and exits when it reaches the exit level.",
		"momentum-reversal":  "Trades strong moves over the lookback. Reverse the signal to trade the opposite direction.",
	}
	ui.Text(c, tr(c, descriptions[a.strategy])).TextColor(muted).Wrap()
	if snapshot := a.researchSample; snapshot != nil {
		ui.Text(c, fmt.Sprintf("%s · %s · %d %s", snapshot.Symbol, snapshot.Timeframe, len(snapshot.History.Bars), tr(c, "loaded candles"))).Wrap().Bold()
		button(c, "Choose a different candle window", false, a.busy, func() { a.researchSample = nil })
	} else {
		ui.Checkbox(c, &a.researchRange, tr(c, "Use a historical range")).Disabled(a.busy)
		if a.researchRange {
			if a.researchEnd == "" && a.researchStart == "" {
				step := model.Interval(a.timeframe)
				end := time.Now().UTC().Truncate(step)
				a.researchEnd, a.researchStart = end.Format(cutoffLayout), end.Add(-280*step).Format(cutoffLayout)
			}
			field(c, "Start (UTC)", &a.researchStart, a.busy)
			field(c, "End exclusive (UTC)", &a.researchEnd, a.busy)
		} else {
			field(c, "Completed candles", &a.researchCount, a.busy)
		}
	}
	button(c, "Run backtest", true, a.busy, a.submitBacktest)
	ui.Box(c).Height(1).Background(border)
	ui.Checkbox(c, &a.researchAdvanced, tr(c, "Strategy settings and costs")).Disabled(a.busy)
	if !a.researchAdvanced {
		return
	}
	keys := make([]string, 0, len(a.parameters))
	for key := range a.parameters {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		field(c, key, a.parameters[key], a.busy)
	}
	if a.strategy == "momentum-reversal" {
		ui.Checkbox(c, &a.reversal, tr(c, "Reverse the momentum signal")).Disabled(a.busy)
	}
	field(c, "Initial capital", &a.capital, a.busy)
	field(c, "Allocation (%)", &a.allocation, a.busy)
	field(c, "Fee (%)", &a.fee, a.busy)
	field(c, "Slippage (%)", &a.slippage, a.busy)
	field(c, "Stop loss (%)", &a.stopLoss, a.busy)
	field(c, "Take profit (%)", &a.takeProfit, a.busy)
}

func (a *desktop) resultPanel(c *ui.Context, fill bool) {
	ui.Text(c, tr(c, "Backtest results")).FontSize(20).Bold()
	content := ui.Column(c).Gap(8)
	if fill {
		content = ui.Scroll(c).Grow(1).MinHeight(0)
	}
	content.Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			if a.result != nil {
				r := a.result
				ui.Text(c, fmt.Sprintf("%s  ·  %s  ·  %s", r.Symbol, r.Exchange, r.StrategyID)).Wrap().TextColor(muted)
				ui.Text(c, fmt.Sprintf("%+.2f%%", r.Metrics.TotalReturn*100)).FontSize(35).Bold()
				ui.Text(c, fmt.Sprintf("Equity %.2f   ·   Drawdown %.2f%%   ·   Trades %d   ·   Fees %.4f",
					r.Metrics.FinalEquity, 100*r.Metrics.MaxDrawdown, r.Metrics.TradeCount, r.Metrics.TotalFees)).Wrap()
				ui.Box(c).Height(132).Background(canvas).Clip().Label(tr(c, "Backtest equity curve")).Draw(equityChart(r.Equity))
				if r.EngineVersion == engine.Version && r.Segment == "" {
					button(c, "Rerun frozen dataset", false, a.busy, a.runAgain)
					button(c, "Restore saved settings", false, a.busy, func() { a.restoreResult(*r) })
					a.sweepControls(c, r)
					a.evaluationHistory(c, r)
				} else if r.Segment != "" {
					ui.Text(c, tr(c, r.Segment)).TextColor(amber).Bold()
				}
				a.resultEvidence(c, r)
			}
			ui.Box(c).Height(1).Background(border)
			ui.Text(c, tr(c, "Saved runs")).FontSize(15).Bold()
			if len(a.results) == 0 {
				ui.Text(c, tr(c, "Run a strategy to start your experiment history")).TextColor(muted).Wrap()
			}
			for _, r := range a.results {
				label := fmt.Sprintf("%s  ·  %s  ·  %+.2f%%  ·  %s", r.Symbol, r.StrategyID, r.Metrics.TotalReturn*100, time.UnixMilli(r.CreatedAt).UTC().Format("Jan 02 15:04"))
				button(c, label, a.result != nil && a.result.ResultID == r.ResultID, a.busy, func() { a.selectResult(r) })
			}
		})
	})
}

func (a *desktop) replayInspector(c *ui.Context) {
	ui.Text(c, tr(c, "Historical Replay")).FontSize(16).Bold()
	s := a.replay
	if s == nil || s.Finished {
		if s != nil {
			ui.Text(c, tr(c, "Session finished")+" · "+s.Symbol).TextColor(muted)
			a.walletView(c, s.Wallet, s.Symbol)
			if s.Notes != "" {
				ui.Text(c, s.Notes).Wrap().Selectable().TextColor(muted)
			}
			button(c, "Return to markets", false, a.busy, func() { a.changeTab(markets) })
		} else {
			ui.Text(c, tr(c, "Freeze the selected market at a past UTC time. Orders fill only after more bars are revealed.")).TextColor(muted).Wrap()
		}
		field(c, "Historical cutoff (UTC)", &a.cutoff, a.busy)
		button(c, "Freeze and start", true, a.busy, a.beginReplay)
		return
	}
	a.walletView(c, s.Wallet, s.Symbol)
	ui.Box(c).Height(1).Background(border)
	ui.Select(c, &a.orderType, []string{"market", "limit", "stop"}).Label(tr(c, "Replay order type")).Disabled(a.busy || a.exhausted)
	field(c, "Base quantity", &a.qty, a.busy || a.exhausted)
	if a.orderType != "market" {
		field(c, "Order price", &a.orderPrice, a.busy || a.exhausted)
	}
	field(c, "Long stop price", &a.replayStop, a.busy || a.exhausted)
	field(c, "Long target price", &a.replayTarget, a.busy || a.exhausted)
	a.ticketButtons(c, a.busy || a.exhausted)
	for i := len(s.Orders) - 1; i >= max(0, len(s.Orders)-12); i-- {
		order := s.Orders[i]
		ui.Text(c, fmt.Sprintf("%s %s · %s · %s", order.Side, order.Quantity, order.Type, order.Status)).Wrap()
		if order.Error != "" {
			ui.Text(c, order.Error).TextColor(amber).Wrap()
		}
		if order.Status == "submitted" {
			button(c, "Cancel "+order.ID[:min(6, len(order.ID))], false, a.busy, func() { a.replayCommand(model.ReplayCommand{Action: "cancel", CancelID: order.ID}) })
		}
	}
	ui.Box(c).Height(1).Background(border)
	ui.Text(c, tr(c, "Replay journal")).Bold()
	ui.TextArea(c, &a.journalNotes).Height(70).Label(tr(c, "Replay notes")).Disabled(a.busy)
	field(c, "Tags (comma separated)", &a.journalTags, a.busy)
	button(c, "Save journal", false, a.busy, func() {
		a.replayCommand(a.replayJournalCommand("journal"))
	})

}
