package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/egoist/mygo/ui"
)

type aiView struct {
	expression, contextText, prompt string
	factorKey                       string
	factor                          *engine.FactorResult
	drafts                          []model.StrategyDraft
	draft                           model.StrategyDraft
	showDrafts                      bool
}

func (a *desktop) brief() (model.Brief, []engine.Candle) {
	if a.replay != nil && a.tab == replayView {
		r := a.replay
		return model.NewBrief(r.Market, r.Bars, r.Source, nil, nil, r.ID), r.Bars
	}
	var quote *model.QuoteEvidence
	m := a.selection()
	data := a.dataset
	var run *engine.Result
	if a.tab == markets && a.market.Symbol != "" {
		m = a.market
	}
	if a.tab == research && a.alpha.mode != alphaResearchMode {
		switch {
		case a.result != nil:
			run, m, data = a.result, a.result.Market, model.Dataset{}
			if a.resultSample != nil {
				data = *a.resultSample
			}
		case a.researchSample != nil:
			data, m = *a.researchSample, a.researchSample.Market
		}
	}
	if data.Market != m {
		data = model.Dataset{}
	}
	if a.quote != nil && a.market == m && run == nil {
		q := model.QuoteContext(*a.quote, time.Now())
		quote = &q
	}
	return model.NewBrief(m, data.History.Bars, data.History.Source, quote, run, ""), data.History.Bars
}

func (a *desktop) loadContextSample() {
	if a.tab != research || a.alpha.mode == alphaResearchMode || a.result == nil || a.resultSample != nil {
		return
	}
	id := a.result.DatasetID
	a.work("Reading frozen backtest candles…", func(ctx context.Context) (commit, error) {
		d, err := api.CandleDataset.Call(ctx, a.runtime, api.ID{ID: id})
		return func() { a.resultSample, a.ai.factor = &d, nil }, err
	})
}

func (a *desktop) validateFactor() {
	b, bars := a.brief()
	expression := a.ai.expression
	key := model.FactorEvidenceKey(b, expression)
	a.work("Validating bounded factor expression…", func(ctx context.Context) (commit, error) {
		result := engine.EvaluateFactor(expression, bars)
		return func() { a.ai.factor, a.ai.factorKey = &result, key }, ctx.Err()
	})
}

func (a *desktop) renderAI(c *ui.Context) {
	if a.renderExperimentContext(c) {
		return
	}
	v := &a.ai
	ui.Text(c, tr(c, "AI Context")).FontSize(16).Bold().Role(ui.RoleHeading)
	b, bars := a.brief()
	ui.Text(c, fmt.Sprintf("%s · %s · %d completed bars", b.Market.Symbol, b.Mode, len(bars))).TextColor(muted).Wrap()
	if b.Research != nil {
		ui.Text(c, "Evidence: "+b.Research.Strategy+" · "+b.Research.ResultID).Wrap().TextColor(muted)
		if len(bars) == 0 {
			button(c, "Load frozen candles", false, a.busy, a.loadContextSample)
		}
	}
	if b.Quote != nil {
		label := "Retrieved " + b.Quote.At
		if b.Quote.Stale {
			label += " · stale"
		}
		ui.Text(c, label).TextColor(muted).Wrap()
	}
	ui.TextArea(c, &v.expression).Height(70).Label(tr(c, "Factor expression")).Font("monospace").Disabled(a.busy)
	button(c, "Validate factor", true, a.busy, a.validateFactor)
	key := model.FactorEvidenceKey(b, v.expression)
	if f := v.factor; f != nil && v.factorKey == key {
		if len(f.Errors) > 0 {
			ui.Text(c, f.Errors[0].Error()).Wrap().TextColor(amber).Role(ui.RoleStatus)
		} else {
			label := "Expression valid"
			if len(f.Values) > 0 {
				if last := f.Values[len(f.Values)-1]; last != nil {
					label += fmt.Sprintf(" · latest %.6g", *last)
				} else {
					label += " · latest input unavailable"
				}
			}
			ui.Text(c, label).Wrap().TextColor(cyan).Role(ui.RoleStatus)
		}
	}
	if v.prompt == "" {
		v.prompt = "Evidence summary"
	}
	ui.Select(c, &v.prompt, []string{"Evidence summary", "Risk review", "Factor hypothesis"}).Label(tr(c, "Prompt template"))
	copyButton := ui.Button(c, tr(c, "Copy context JSON")).Tooltip("Copy context for the current market or frozen replay")
	if copyButton.Clicked() {
		fresh, _ := a.brief()
		data, err := json.MarshalIndent(fresh, "", "  ")
		if err != nil {
			a.setError(err)
		} else {
			c.WriteClipboardThen(string(data), func(err error) { a.feedback("Context copied", err) })
		}
	}
	promptButton := ui.Button(c, tr(c, "Copy prompt and evidence"))
	if promptButton.Clicked() {
		fresh, _ := a.brief()
		data, err := json.MarshalIndent(fresh, "", "  ")
		if err != nil {
			a.setError(err)
		} else {
			text := model.ResearchPrompt(v.prompt) + "\n\n```json\n" + string(data) + "\n```"
			c.WriteClipboardThen(text, func(err error) { a.feedback("Prompt and evidence copied", err) })
		}
	}
	if !a.frozen() {
		a.renderDrafts(c)
	}
}

func (a *desktop) renderExperimentContext(c *ui.Context) bool {
	var evidence any
	switch {
	case a.tab == research && a.alpha.mode == alphaResearchMode:
		ui.Text(c, "AlphaLab").Bold().Role(ui.RoleHeading)
		if review := a.alpha.review; review != nil {
			run := review.Run
			evidence = struct {
				model.AlphaRunSummary
				Currency string             `json:"currency"`
				Version  string             `json:"engine_version"`
				Screen   engine.AlphaScreen `json:"screen"`
			}{model.AlphaRunSummary{ID: run.ID, Input: run.Input, Metrics: run.Metrics}, run.Currency, run.EngineVersion, review.Screen}
			ui.Text(c, run.Input.Expression).Font("monospace").Wrap()
		}
	case a.tab == arbitrage:
		ui.Text(c, tr(c, "Arbitrage")).Bold().Role(ui.RoleHeading)
		if run := a.opportunities.run; run != nil {
			evidence = run
			ui.Text(c, run.RunID).Wrap()
		}
	default:
		return false
	}
	if evidence == nil {
		ui.Text(c, tr(c, "Open a saved experiment to copy its evidence.")).TextColor(muted).Wrap()
		return true
	}
	button(c, "Copy context JSON", false, a.busy || a.frozen(), func() {
		payload, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			a.feedback("", err)
			return
		}
		c.WriteClipboardThen(string(payload), func(err error) { a.feedback("Context copied", err) })
	})
	return true
}

func (a *desktop) renderDrafts(c *ui.Context) {
	v := &a.ai
	ui.Checkbox(c, &v.showDrafts, tr(c, "Strategy drafts"))
	if !v.showDrafts {
		return
	}
	button(c, "Load saved drafts", false, a.busy, func() {
		a.work("Loading text drafts…", func(ctx context.Context) (commit, error) {
			items, err := api.Drafts.Call(ctx, a.runtime, api.Empty{})
			return func() { a.ai.drafts = items }, err
		})
	})
	for _, draft := range v.drafts {
		button(c, draft.Name, draft.ID == v.draft.ID, a.busy, func() { v.draft = draft })
	}
	button(c, "New draft", false, a.busy, func() { v.draft = model.StrategyDraft{} })
	field(c, "Draft name", &v.draft.Name, a.busy)
	ui.TextArea(c, &v.draft.Source).Height(100).Label(tr(c, "Strategy source text")).Font("monospace").Disabled(a.busy)
	button(c, "Save text draft", false, a.busy || v.draft.Name == "", func() {
		draft := v.draft
		a.work("Saving strategy text…", func(ctx context.Context) (commit, error) {
			out, err := api.SaveDraft.Call(ctx, a.runtime, draft)
			if err != nil {
				return nil, err
			}
			items, err := api.Drafts.Call(ctx, a.runtime, api.Empty{})
			return func() { a.ai.draft, a.ai.drafts = out, items }, err
		})
	})
}
