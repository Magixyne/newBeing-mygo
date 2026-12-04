package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/egoist/mygo/ui"
)

type sweepView struct {
	expanded                                          bool
	parameter, mode, metric, from, to, step, drawdown string
	result                                            *engine.SweepResult
	fixed                                             *engine.HoldoutResult
	split                                             string
	fixedDataset                                      string
	history                                           []model.EvaluationSummary
}

func newSweepView() sweepView {
	return sweepView{mode: "walk-forward", metric: "totalReturn", step: "1", split: "70"}
}

func (a *desktop) resultEvidence(c *ui.Context, r *engine.Result) {
	if n := len(r.Equity); n > 0 {
		date := func(at int64) string { return time.UnixMilli(at).UTC().Format("Jan 02 15:04") }
		ui.Text(c, fmt.Sprintf("%d bars · %s – %s UTC", n, date(r.Equity[0].Timestamp), date(r.Equity[n-1].Timestamp))).TextColor(muted).Wrap()
	}
	options := []string{tr(c, "Choose a comparable run")}
	matching := []*engine.Result{nil}
	selected := options[0]
	for i := range a.results {
		entry := &a.results[i]
		if entry.ResultID == r.ResultID || entry.DatasetID != r.DatasetID || entry.EngineVersion != r.EngineVersion {
			continue
		}
		label := fmt.Sprintf("%s · %+.2f%% · %s", entry.StrategyID, entry.Metrics.TotalReturn*100, entry.ResultID[:min(8, len(entry.ResultID))])
		options, matching = append(options, label), append(matching, entry)
		if entry.ResultID == a.comparisonID {
			selected = label
		}
	}
	if len(matching) > 1 {
		ui.Select(c, &selected, options).Label(tr(c, "Compare on identical frozen candles"))
		if i := slices.Index(options, selected); i > 0 {
			other := matching[i]
			a.comparisonID = other.ResultID
			ui.Text(c, fmt.Sprintf("Other run  %+.2f%% return · %.2f%% drawdown · %d trades",
				other.Metrics.TotalReturn*100, other.Metrics.MaxDrawdown*100, other.Metrics.TradeCount)).Wrap()
			ui.Text(c, fmt.Sprintf("Selected minus other  %+.2f percentage points in return",
				(r.Metrics.TotalReturn-other.Metrics.TotalReturn)*100)).TextColor(muted).Wrap()
		} else {
			a.comparisonID = ""
		}
	}
	if len(r.Trades) == 0 {
		ui.Text(c, tr(c, "No trades were generated on this sample.")).TextColor(muted).Wrap()
		return
	}
	ui.Checkbox(c, &a.showTrades, tr(c, "Show all simulated trades"))
	if a.showTrades {
		cols := []ui.TableColumn{{Title: tr(c, "Exit time (UTC)"), Width: 130}, {Title: tr(c, "Side"), Width: 65},
			{Title: tr(c, "Net P&L"), Width: 98, Align: ui.End}, {Title: tr(c, "Exit reason"), Width: 150}}
		ui.Table(c, &a.researchTrades, cols, len(r.Trades), func(row, col int) {
			t := r.Trades[row]
			values := []string{time.UnixMilli(t.ExitTime).UTC().Format("Jan 02 15:04"), string(t.Side), fmt.Sprintf("%+.4f", t.NetPnL), t.ExitReason}
			ui.Text(c, values[col]).Tooltip(values[col])
		}).Height(220).Label(tr(c, "Simulated trades"))
	}
}

func (a *desktop) sweepControls(c *ui.Context, r *engine.Result) {
	v := &a.sweep
	ui.Checkbox(c, &v.expanded, tr(c, "Parameter sweep")).Disabled(a.busy)
	if !v.expanded {
		return
	}
	keys := []string{}
	for key, raw := range r.Parameters {
		if _, ok := raw.(float64); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	if len(keys) == 0 {
		return
	}
	if !slices.Contains(keys, v.parameter) {
		v.parameter = keys[0]
		v.from = strconv.FormatFloat(r.Parameters[v.parameter].(float64), 'f', -1, 64)
		v.to = v.from
	}
	ui.Select(c, &v.parameter, keys).Width(180).Label(tr(c, "Sweep parameter")).Disabled(a.busy)
	display := 0
	modes := []string{"walk-forward", "fixed holdout", "full-sample"}
	display = max(0, slices.Index(modes, v.mode))
	ui.Tabs(c, &display, tr(c, "Walk-forward"), tr(c, "Fixed holdout"), tr(c, "Full sample")).Label(tr(c, "Evaluation mode"))
	v.mode = modes[display]
	if v.mode == "walk-forward" {
		ui.Select(c, &v.metric, []string{"totalReturn", "sharpeRatio"}).Width(165).Label(tr(c, "Training selection metric")).Disabled(a.busy)
	}
	ui.Row(c).Gap(8).Children(func() {
		for _, f := range []struct {
			name  string
			value *string
		}{{"From", &v.from}, {"To", &v.to}, {"Step", &v.step}} {
			ui.Text(c, f.name).TextColor(muted)
			ui.TextInput(c, f.value).Label(f.name).Width(65).Disabled(a.busy)
		}
	})
	if v.mode == "walk-forward" {
		ui.TextInput(c, &v.drawdown).Width(190).Label(tr(c, "Training drawdown cap")).Placeholder("Training drawdown cap %").Disabled(a.busy)
	}
	if v.mode == "fixed holdout" {
		field(c, "Training portion (%)", &v.split, a.busy)
	}
	button(c, "Sweep frozen dataset", false, a.busy, func() { a.runSweep(*r) })
	if v.mode == "fixed holdout" {
		if report := v.fixed; report != nil && v.fixedDataset == r.DatasetID && report.Input.StrategyID == r.StrategyID {
			train := report.Training[report.Selected]
			ui.Text(c, fmt.Sprintf("Training (%d bars)  %+.2f%%", report.Train.End-report.Train.Start, train.Metrics.TotalReturn*100)).Wrap()
			ui.Text(c, fmt.Sprintf("Holdout (%d bars)  %+.2f%%", report.Test.End-report.Test.Start, report.Holdout.Metrics.TotalReturn*100)).Bold().Wrap()
			ui.Text(c, fmt.Sprintf("Selected on training data  %v", train.Parameters)).TextColor(muted).Wrap()
		}
		return
	}
	if v.result == nil || v.result.DatasetID != r.DatasetID || v.result.StrategyID != r.StrategyID {
		return
	}
	report := v.result
	if report.Final != nil {
		ui.Text(c, fmt.Sprintf("Final holdout   %+.2f%% · %s = %g", report.Final.Holdout.TotalReturn*100, report.Input.Parameter, report.Final.Value)).Bold().Wrap()
		for n, fold := range report.Validation {
			ui.Text(c, fmt.Sprintf("Validation %d   %+.2f%% · %s = %g", n+1, fold.Holdout.TotalReturn*100, report.Input.Parameter, fold.Value)).Wrap()
		}
	} else {
		ui.Text(c, tr(c, "In-sample results")).TextColor(amber)
		for _, candidate := range report.Candidates {
			ui.Text(c, fmt.Sprintf("%s = %g   %+.2f%%", report.Input.Parameter, candidate.Value, 100*candidate.Metrics.TotalReturn)).Wrap()
		}
	}
}

func (a *desktop) runSweep(r engine.Result) {
	v := a.sweep
	input := engine.SweepInput{Parameter: v.parameter, Mode: v.mode}
	for _, field := range []struct {
		name, raw string
		target    *float64
	}{{"From", v.from, &input.From}, {"To", v.to, &input.To}, {"Step", v.step, &input.Step}} {
		value, err := parseRequired(field.raw, field.name, 1)
		if err != nil {
			a.setError(err)
			return
		}
		*field.target = value
	}
	if v.mode == "walk-forward" {
		input.Metric = v.metric
		var err error
		input.MaxDD, err = parseOptional(v.drawdown, "training drawdown cap", 100)
		if err != nil {
			a.setError(err)
			return
		}
	}
	if v.mode == "fixed holdout" {
		n, err := strconv.Atoi(v.split)
		if err != nil || n < 1 || n > 99 {
			a.setError(errors.New("enter a training percentage from 1 to 99"))
			return
		}
		candidates, err := engine.SweepCandidates(r.Parameters, input)
		if err != nil {
			a.setError(err)
			return
		}
		request := engine.HoldoutInput{DatasetID: r.DatasetID, StrategyID: r.StrategyID, Config: r.Assumptions, Candidates: candidates, Split: len(r.Equity) * n / 100}
		a.work("Selecting on training data and testing the fixed holdout…", func(ctx context.Context) (commit, error) {
			report, err := api.Evaluate.Call(ctx, a.runtime, request)
			return func() { a.sweep.fixed, a.sweep.fixedDataset = &report, r.DatasetID }, err
		})
		return
	}
	a.work("Running parameter sweep on frozen candles…", func(ctx context.Context) (commit, error) {
		report, err := api.RunSweep.Call(ctx, a.runtime, api.SweepRequest{ResultID: r.ResultID, Sweep: input})
		return func() { a.sweep.result = &report }, err
	})
}

func (a *desktop) evaluationHistory(c *ui.Context, r *engine.Result) {
	button(c, "Load saved evaluations", false, a.busy, func() {
		a.work("Reading saved evaluations…", func(ctx context.Context) (commit, error) {
			rows, err := api.EvaluationHistory.Call(ctx, a.runtime, api.EvaluationQuery{DatasetID: r.DatasetID, Strategy: r.StrategyID})
			return func() { a.sweep.history = rows }, err
		})
	})
	if a.sweep.history == nil {
		return
	}
	if len(a.sweep.history) == 0 {
		ui.Text(c, tr(c, "No evaluations for this sample and strategy.")).TextColor(muted).Wrap()
	}
	modes := map[string]string{"fixed holdout": "Fixed holdout", "walk-forward": "Walk-forward", "full-sample": "Full sample"}
	for _, report := range a.sweep.history {
		label := tr(c, modes[report.Mode]) + " · " + time.UnixMilli(report.Created).UTC().Format("Jan 02 15:04 UTC")
		if report.Train != nil && report.Test != nil {
			label += fmt.Sprintf(" · %s %+.2f%% · %s %+.2f%%", tr(c, "Training"), *report.Train*100, tr(c, "Holdout"), *report.Test*100)
		}
		ui.Text(c, label).Wrap()
	}
}
