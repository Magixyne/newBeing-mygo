package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const alphaResearchMode = 1

type alphaView struct {
	mode                          int
	datasetID                     string
	datasets                      []model.AlphaDatasetSummary
	recent                        []model.AlphaRunSummary
	venue, pairs, count           string
	expression, start, end        string
	universe, neutralization      string
	decay, book, truncation, fee  string
	pasteurize, advanced, capture bool
	runID, hypothesis             string
	review                        *model.AlphaReview
	pool                          []model.AlphaPoolEntry
	feedback                      model.AlphaFeedback
}

func newAlphaView() alphaView {
	return alphaView{
		venue: "coinbaseexchange", pairs: "BTC/USD, ETH/USD, SOL/USD", count: "260",
		expression: "rank(-ts_delta(close, 5))", universe: "ALL", neutralization: "MARKET", decay: "0",
		book: "20000000", truncation: "8", fee: "0", pasteurize: true,
	}
}

func (a *desktop) researchModeSelector(c *ui.Context) {
	v := &a.alpha
	ui.Row(c).Padding(8, 14, 0).Children(func() {
		before := v.mode
		ui.Tabs(c, &v.mode, tr(c, "Backtest"), tr(c, "AlphaLab")).Label(tr(c, "Research mode"))
		if before == v.mode {
			return
		}
		if a.busy || a.frozen() {
			v.mode = before
			return
		}
		a.compactPane = 1
		a.refreshResearch()
	})
}

func (a *desktop) refreshResearch() {
	if a.alpha.mode == alphaResearchMode {
		a.refreshAlpha()
		return
	}
	a.work("Loading saved runs…", func(ctx context.Context) (commit, error) {
		results, err := api.Backtests.Call(ctx, a.runtime, api.Empty{})
		return func() { a.results = results }, err
	})
}

func (a *desktop) refreshAlpha() {
	a.work("Loading AlphaLab research…", func(ctx context.Context) (commit, error) {
		lab, err := api.AlphaLab.Call(ctx, a.runtime, api.Empty{})
		return func() {
			v := &a.alpha
			v.datasets, v.recent, v.pool = lab.Datasets, lab.Runs, lab.Pool
			if !slices.ContainsFunc(v.datasets, func(d model.AlphaDatasetSummary) bool { return d.ID == v.datasetID }) {
				v.datasetID = ""
				if len(v.datasets) > 0 {
					v.datasetID = v.datasets[0].ID
				}
			}
		}, err
	})
}

func (a *desktop) selectAlphaDataset(dataset model.AlphaDatasetSummary) {
	v := &a.alpha
	v.datasets = slices.DeleteFunc(v.datasets, func(old model.AlphaDatasetSummary) bool { return old.ID == dataset.ID })
	v.datasets = append([]model.AlphaDatasetSummary{dataset}, v.datasets...)
	v.datasetID, v.start, v.end = dataset.ID, "", ""
	a.status = "AlphaLab dataset frozen"
}

func (a *desktop) importAlpha() {
	if a.window == nil || a.busy || a.frozen() {
		return
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.window, Title: "Import AlphaLab panel", Filters: []mygo.FileFilter{{Name: "AlphaLab JSON", Extensions: []string{"json"}}},
	})
	if err != nil {
		a.setError(err)
		return
	}
	if len(paths) == 0 {
		return
	}
	a.importAlphaPath(paths[0])
}

func (a *desktop) importAlphaPath(path string) {
	a.workFor("Freezing AlphaLab panel…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		dataset, err := api.ImportAlpha.Call(ctx, a.runtime, file)
		return func() { a.selectAlphaDataset(dataset) }, err
	})
}

func (a *desktop) captureAlpha() {
	v := &a.alpha
	count, err := strconv.Atoi(strings.TrimSpace(v.count))
	if err != nil {
		a.setError(fmt.Errorf("completed candles must be an integer"))
		return
	}
	in := model.AlphaCapture{Exchange: v.venue, Symbols: strings.Split(v.pairs, ","), Count: count}
	a.workFor("Freezing public daily candles…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		dataset, err := api.CaptureAlpha.Call(ctx, a.runtime, in)
		return func() { a.selectAlphaDataset(dataset) }, err
	})
}

func (v *alphaView) input() (engine.AlphaInput, error) {
	decay, err := strconv.Atoi(strings.TrimSpace(v.decay))
	if err != nil {
		return engine.AlphaInput{}, fmt.Errorf("decay must be a whole number of sessions")
	}
	book, err := parseRequired(v.book, "gross book", 1)
	if err != nil {
		return engine.AlphaInput{}, err
	}
	cap, err := parseRequired(v.truncation, "name cap", 100)
	if err != nil {
		return engine.AlphaInput{}, err
	}
	fee, err := parseRequired(v.fee, "fee", 100)
	if err != nil {
		return engine.AlphaInput{}, err
	}
	pasteurize := v.pasteurize
	return engine.AlphaInput{DatasetID: v.datasetID, Expression: strings.TrimSpace(v.expression), Settings: engine.AlphaSettings{
		StartDate: strings.TrimSpace(v.start), EndDate: strings.TrimSpace(v.end), Universe: strings.ToUpper(strings.TrimSpace(v.universe)),
		Neutralization: v.neutralization, Decay: decay, BookSize: book, Truncation: &cap, FeeRate: fee, Pasteurize: &pasteurize,
	}}, nil
}

func (a *desktop) runAlpha() {
	in, err := a.alpha.input()
	if err != nil {
		a.setError(err)
		return
	}
	a.simulateAlpha(in)
}

func (a *desktop) simulateAlpha(in engine.AlphaInput) {
	a.workFor("Simulating alpha at recorded opens…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		review, err := api.RunAlpha.Call(ctx, a.runtime, in)
		return func() {
			a.showAlpha(review)
			run := review.Run
			v := &a.alpha
			v.recent = slices.DeleteFunc(v.recent, func(old model.AlphaRunSummary) bool { return old.ID == run.ID })
			v.recent = append([]model.AlphaRunSummary{{ID: run.ID, Input: run.Input, Metrics: run.Metrics}}, v.recent...)
			v.recent = v.recent[:min(len(v.recent), 50)]
		}, err
	})
}

func (a *desktop) openAlpha(id string) {
	a.work("Loading saved AlphaLab run…", func(ctx context.Context) (commit, error) {
		review, err := api.ReviewAlpha.Call(ctx, a.runtime, api.ID{ID: id})
		return func() { a.showAlpha(review) }, err
	})
}

func (a *desktop) showAlpha(review model.AlphaReview) {
	v := &a.alpha
	if v.review == nil || v.review.Run.ID != review.Run.ID {
		v.hypothesis, v.feedback = "", model.AlphaFeedback{}
	}
	v.review, v.runID = &review, review.Run.ID
	a.compactPane = 0
}

func (a *desktop) saveAlphaPool(id string) {
	hypothesis := a.alpha.hypothesis
	a.work("Checking local factor-pool correlation…", func(ctx context.Context) (commit, error) {
		entry, err := api.AdmitAlpha.Call(ctx, a.runtime, api.AlphaAdmission{ID: id, Hypothesis: hypothesis})
		return func() {
			a.upsertAlphaPool(entry)
			a.status = "Factor added to pool"
		}, err
	})
}

func (a *desktop) recordAlphaFeedback(id string) {
	feedback := a.alpha.feedback
	a.work("Recording factor feedback…", func(ctx context.Context) (commit, error) {
		entry, err := api.RecordAlphaFeedback.Call(ctx, a.runtime, api.AlphaFeedbackRequest{ID: id, Feedback: feedback})
		return func() {
			a.upsertAlphaPool(entry)
			a.alpha.feedback = model.AlphaFeedback{}
			a.status = "Factor feedback saved"
		}, err
	})
}

func (a *desktop) upsertAlphaPool(entry model.AlphaPoolEntry) {
	pool := &a.alpha.pool
	if i := slices.IndexFunc(*pool, func(old model.AlphaPoolEntry) bool { return old.RunID == entry.RunID }); i >= 0 {
		(*pool)[i] = entry
	} else {
		*pool = append([]model.AlphaPoolEntry{entry}, *pool...)
	}
}

func (a *desktop) alphaInspector(c *ui.Context) {
	v := &a.alpha
	disabled := a.busy || a.frozen()
	ui.Text(c, tr(c, "AlphaLab setup")).FontSize(18).Bold().Role(ui.RoleHeading)
	button(c, "Import AlphaLab JSON…", false, disabled, a.importAlpha)
	ui.Checkbox(c, &v.capture, tr(c, "Use public daily candles")).Disabled(disabled)
	if v.capture {
		ui.Select(c, &v.venue, model.Exchanges).Label(tr(c, "Exchange")).Disabled(disabled)
		field(c, "Same-currency pairs (comma separated)", &v.pairs, disabled)
		field(c, "Completed candles", &v.count, disabled)
		button(c, "Freeze daily candles", false, disabled, a.captureAlpha)
	}
	if len(v.datasets) > 0 {
		labels := make([]string, len(v.datasets))
		var selected string
		for i, data := range v.datasets {
			digest := strings.TrimPrefix(data.ID, "sha256:")
			labels[i] = data.Name + " · " + data.EndDate + " · " + digest[:min(12, len(digest))]
			if data.ID == v.datasetID {
				selected = labels[i]
			}
		}
		ui.Select(c, &selected, labels).Label(tr(c, "Frozen AlphaLab dataset")).Disabled(disabled)
		if i := slices.Index(labels, selected); i >= 0 {
			data := v.datasets[i]
			if v.datasetID != data.ID {
				v.datasetID, v.start, v.end = data.ID, "", ""
			}
			ui.Text(c, data.Source+" · "+data.StartDate+" – "+data.EndDate).Wrap().FontSize(12).TextColor(muted)
		}
	}
	ui.Text(c, tr(c, "Factor expression")).TextColor(muted)
	ui.TextArea(c, &v.expression).Label(tr(c, "Factor expression")).Height(96).Font("monospace").Disabled(disabled)
	ui.Checkbox(c, &v.advanced, tr(c, "Factor settings and dates")).Disabled(disabled)
	if v.advanced {
		field(c, "First session (YYYY-MM-DD)", &v.start, disabled)
		field(c, "Last session (YYYY-MM-DD)", &v.end, disabled)
		field(c, "Universe", &v.universe, disabled)
		ui.Select(c, &v.neutralization, []string{"NONE", "MARKET", "SECTOR", "INDUSTRY", "SUBINDUSTRY"}).Label(tr(c, "Neutralization")).Disabled(disabled)
		field(c, "Decay (sessions)", &v.decay, disabled)
		field(c, "Gross book", &v.book, disabled)
		field(c, "Name cap (%)", &v.truncation, disabled)
		field(c, "Fee (%)", &v.fee, disabled)
		ui.Checkbox(c, &v.pasteurize, tr(c, "Limit factor inputs to the universe")).Disabled(disabled)
	}
	button(c, "Run alpha simulation", true, disabled || v.datasetID == "" || strings.TrimSpace(v.expression) == "", a.runAlpha)
	ui.Box(c).Height(1).Background(border)
	if len(v.recent) != 0 {
		labels := make([]string, len(v.recent)+1)
		labels[0] = tr(c, "Choose a saved run")
		selected := labels[0]
		for i, run := range v.recent {
			line, _, _ := strings.Cut(run.Input.Expression, "\n")
			if len(line) > 52 {
				end := 52
				for !utf8.RuneStart(line[end]) {
					end--
				}
				line = line[:end] + "…"
			}
			digest := strings.TrimPrefix(run.ID, "sha256:")
			labels[i+1] = line + " · " + run.Input.Settings.EndDate + " · " + digest[:min(8, len(digest))]
			if v.runID == run.ID {
				selected = labels[i+1]
			}
		}
		before := selected
		ui.Select(c, &selected, labels).Label(tr(c, "Recent alpha runs")).Disabled(disabled)
		if i := slices.Index(labels, selected); i > 0 && selected != before && !disabled {
			a.openAlpha(v.recent[i-1].ID)
		}
	}
	field(c, "Saved AlphaLab run ID", &v.runID, disabled)
	button(c, "Open saved alpha run", false, disabled || strings.TrimSpace(v.runID) == "", func() { a.openAlpha(strings.TrimSpace(v.runID)) })
	button(c, "Refresh AlphaLab research", false, disabled, a.refreshAlpha)
}

func (a *desktop) alphaReport(c *ui.Context, fill bool) {
	ui.Text(c, tr(c, "AlphaLab")).FontSize(20).Bold().Role(ui.RoleHeading)
	body := func() {
		ui.Column(c).Gap(8).AlignItems(ui.Stretch).Children(func() {
			if a.alpha.review == nil {
				ui.Text(c, tr(c, "Freeze a dataset and run a factor from AlphaLab setup.")).TextColor(muted).Wrap()
			} else {
				a.alphaResult(c, *a.alpha.review)
			}
			a.alphaPool(c)
		})
	}
	if fill {
		ui.Scroll(c).Grow(1).MinHeight(0).Children(body)
	} else {
		body()
	}
}

func (a *desktop) alphaResult(c *ui.Context, review model.AlphaReview) {
	v, run := &a.alpha, review.Run
	disabled := a.busy || a.frozen()
	ui.Text(c, run.Input.Expression).Font("monospace").Wrap()
	ui.Text(c, fmt.Sprintf("%s – %s · %s · %s", run.Input.Settings.StartDate, run.Input.Settings.EndDate, run.Input.Settings.Universe, run.Currency)).TextColor(muted).Wrap()
	ui.Text(c, tr(c, "Signals rebalance at the next recorded open.")).TextColor(muted).Wrap()
	alphaMetricSummary(c, run.Metrics)
	if len(run.Yearly) > 1 {
		ui.Text(c, tr(c, "Yearly results")).Bold().Role(ui.RoleHeading)
		for _, y := range run.Yearly {
			ui.Text(c, fmt.Sprintf("%d   %s %s   %s %.2f%%", y.Year, tr(c, "Sharpe"), alphaNumber(c, y.Metrics.Sharpe), tr(c, "Annual return"), 100*y.Metrics.Returns)).Wrap()
		}
	}
	button(c, "Rerun saved alpha", true, disabled, func() { a.simulateAlpha(run.Input) })
	ui.Row(c).Gap(8).Children(func() {
		button(c, "Copy run ID", false, disabled, func() {
			c.WriteClipboardThen(run.ID, func(err error) { a.feedback("AlphaLab run ID copied", err) })
		})
		button(c, "Copy factor setup", false, disabled, func() {
			text, err := json.MarshalIndent(run.Input, "", "  ")
			if err != nil {
				a.feedback("", err)
				return
			}
			c.WriteClipboardThen(string(text), func(err error) { a.feedback("Factor setup copied", err) })
		})
	})
	ui.Text(c, tr(c, "Local screening")).Bold().Role(ui.RoleHeading)
	for _, check := range review.Screen.Checks {
		label := tr(c, alphaCheckName(check.Name)) + " · " + tr(c, check.Status)
		if check.Value != nil {
			if check.Name == "max_weight" || check.Name == "turnover" {
				label += fmt.Sprintf(" · %.2f%%", *check.Value*100)
			} else {
				label += fmt.Sprintf(" · %.4g", *check.Value)
			}
		}
		ui.Text(c, label).Wrap()
		if check.Detail != "" && check.Status == "unavailable" {
			ui.Text(c, check.Detail).TextColor(muted).FontSize(12).Wrap()
		}
	}
	for _, universe := range []string{"TOP1000", "TOP500"} {
		if why := review.MissingSamples[universe]; why != "" {
			ui.Text(c, universe+" · "+why).TextColor(muted).FontSize(12).Wrap()
		}
	}
	if !slices.ContainsFunc(v.pool, func(entry model.AlphaPoolEntry) bool { return entry.RunID == run.ID }) {
		if review.Screen.LocalPass {
			field(c, "Research hypothesis", &v.hypothesis, disabled)
			button(c, "Add factor to pool", true, disabled || strings.TrimSpace(v.hypothesis) == "", func() { a.saveAlphaPool(run.ID) })
		}
		return
	}
	field(c, "Feedback status", &v.feedback.Status, disabled)
	field(c, "Feedback reference", &v.feedback.Reference, disabled)
	field(c, "Feedback notes", &v.feedback.Notes, disabled)
	button(c, "Record factor feedback", false, disabled || strings.TrimSpace(v.feedback.Status) == "", func() { a.recordAlphaFeedback(run.ID) })
}

func alphaCheckName(name string) string {
	switch name {
	case "max_weight":
		return "Maximum instrument weight"
	case "sharpe":
		return "Sharpe"
	case "fitness":
		return "Fitness"
	case "turnover":
		return "Turnover"
	case "is_ladder":
		return "In-sample Sharpe ladder"
	case "weight_count":
		return "Instrument count and coverage"
	case "production_correlation":
		return "Production correlation"
	case "sub_top1000":
		return "TOP1000 Sharpe"
	case "sub_top500":
		return "TOP500 Sharpe"
	default:
		return name
	}
}

func alphaMetricSummary(c *ui.Context, m engine.AlphaMetrics) {
	ui.Text(c, fmt.Sprintf("%s %s   %s %s   %s %.2f%%", tr(c, "Sharpe"), alphaNumber(c, m.Sharpe), tr(c, "Fitness"), alphaNumber(c, m.Fitness), tr(c, "Annual return"), 100*m.Returns)).Bold().Wrap()
	ui.Text(c, fmt.Sprintf("%s %.2f%%   %s %.2f%%   %s %s", tr(c, "Turnover"), 100*m.Turnover, tr(c, "Drawdown"), 100*m.Drawdown, tr(c, "Margin (bps)"), alphaNumber(c, m.MarginBPS))).Wrap()
}

func alphaNumber(c *ui.Context, value *float64) string {
	if value == nil {
		return tr(c, "unavailable")
	}
	return fmt.Sprintf("%.2f", *value)
}

func (a *desktop) alphaPool(c *ui.Context) {
	ui.Box(c).Height(1).Background(border)
	ui.Text(c, tr(c, "Factor pool")).Bold().Role(ui.RoleHeading)
	if len(a.alpha.pool) == 0 {
		ui.Text(c, tr(c, "No factors have passed local admission.")).TextColor(muted).Wrap()
		return
	}
	for _, entry := range a.alpha.pool {
		ui.Text(c, entry.Hypothesis).Bold().Wrap()
		ui.Text(c, entry.Input.Expression).Font("monospace").Wrap()
		for _, feedback := range entry.Feedback {
			line := feedback.Status
			if feedback.Reference != "" {
				line += " · " + feedback.Reference
			}
			if feedback.Notes != "" {
				line += " · " + feedback.Notes
			}
			ui.Text(c, line).Wrap().TextColor(muted)
		}
		button(c, "Open saved alpha run", false, a.busy || a.frozen(), func() { a.openAlpha(entry.RunID) })
	}
}
