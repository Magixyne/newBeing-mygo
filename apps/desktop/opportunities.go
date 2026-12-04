package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"github.com/shopspring/decimal"
)

type opportunityView struct {
	stressMode, stressValue   string
	form                      experimentForm
	selected, buyFee, sellFee string
	derivative, duration      string
	datasets                  []model.ArbDataset
	report                    *model.OpportunityReport
	specs                     []engine.ArbSpec
	specID, draft             string
	mode                      string
	run                       *model.ArbRun
	fills                     model.ArbFillPage
	comparison                *model.ArbComparison
	stressOffset              int
	fillOffset                int
	fillTable                 ui.ListState
}

const arbStressPageSize = 20

func (a *desktop) refreshArbitrage() {
	a.work("Loading local evidence…", func(ctx context.Context) (commit, error) {
		lab, err := api.ArbitrageLab.Call(ctx, a.runtime, api.Empty{})
		datasets, specs := lab.Datasets, lab.Specs
		return func() {
			v := &a.opportunities
			v.datasets, v.specs = datasets, specs
			if v.selected == "" && len(datasets) > 0 {
				v.selected = datasets[0].ID
			}
			if v.specID == "" && len(specs) > 0 {
				v.specID = specs[0].ID
			}
			if v.mode == "Runs" && v.specID != "" {
				a.inspectArbitrage()
			}
		}, err
	})
}

func (a *desktop) captureArbitrage() {
	v := &a.opportunities
	dur, err := strconv.ParseInt(strings.TrimSpace(v.duration), 10, 64)
	if err != nil || dur < 1 || dur > 40 {
		a.setError(errors.New("capture duration must be 1–40 seconds"))
		return
	}
	m := a.selection()
	input := model.CaptureInput{Spot: &m, Derivative: strings.TrimSpace(v.derivative), DurationMS: dur * 1000}
	a.work("Recording public event evidence…", func(ctx context.Context) (commit, error) {
		out, err := api.CaptureArbitrage.Call(ctx, a.runtime, input)
		return func() {
			x := &a.opportunities
			x.datasets = prependDataset(x.datasets, out.Dataset)
			x.selected, x.report = out.Dataset.ID, nil
			a.status = fmt.Sprintf("Recorded %d events · %s", out.Dataset.Events, out.Stop)
			if len(out.Warnings) > 0 {
				a.status += " · " + strings.Join(out.Warnings, " · ")
				a.statusError = true
			}
		}, err
	})
}

func prependDataset(list []model.ArbDataset, d model.ArbDataset) []model.ArbDataset {
	return append([]model.ArbDataset{d}, slices.DeleteFunc(list, func(item model.ArbDataset) bool { return item.ID == d.ID })...)
}

func (a *desktop) importEvidenceFile() {
	if a.busy || a.window == nil {
		return
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.window, Title: "Import recorded events", Filters: []mygo.FileFilter{{Name: "Event JSON", Extensions: []string{"json"}}}})
	if err != nil {
		a.setError(err)
		return
	}
	if len(paths) == 0 {
		return
	}
	a.importPath(paths[0])
}

func (a *desktop) importPath(path string) {
	a.workFor("Importing recorded event file…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		meta, err := api.ImportArbitrage.Call(ctx, a.runtime, f)
		return func() {
			v := &a.opportunities
			v.datasets = prependDataset(v.datasets, meta)
			v.selected, v.report = meta.ID, nil
		}, err
	})
}

func (a *desktop) analyzeEvents() {
	v := a.opportunities
	buy, err := optionalFee(v.buyFee)
	if err != nil {
		a.setError(err)
		return
	}
	sell, err := optionalFee(v.sellFee)
	if err != nil {
		a.setError(err)
		return
	}
	id := v.selected
	a.work("Comparing observed executable depth…", func(ctx context.Context) (commit, error) {
		report, err := api.ArbOpportunities.Call(ctx, a.runtime, api.OpportunityRequest{Dataset: id, BuyFee: buy, SellFee: sell})
		return func() { a.opportunities.report = &report }, err
	})
}

func optionalFee(value string) (*decimal.Decimal, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if len(value) > 24 || strings.ContainsAny(value, "eE+") {
		return nil, errors.New("invalid taker fee percentage")
	}
	v, err := decimal.NewFromString(value)
	if err != nil || v.Sign() < 0 || v.GreaterThan(decimal.NewFromInt(10)) {
		return nil, errors.New("taker fee percentage must be between zero and ten")
	}
	v = v.Shift(-2)
	return &v, nil
}

func (a *desktop) draftArbitrage(op engine.Opportunity) {
	id := a.opportunities.selected
	a.work("Loading instrument lot rules…", func(ctx context.Context) (commit, error) {
		d, err := api.DraftArbitrage.Call(ctx, a.runtime, api.ArbDraftRequest{Dataset: id, Opportunity: op})
		if err != nil {
			return nil, err
		}
		return func() {
			a.opportunities.form, a.opportunities.mode = newExperimentForm(d), "Experiment"
		}, nil
	})
}

func readStrict[T any](r io.Reader) (T, error) {
	var value T
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return value, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return value, errors.New("trailing data after JSON document")
	}
	return value, nil
}

func (a *desktop) freezeArbitrage() {
	d, err := a.opportunities.form.draft(a.opportunities.draft)
	if err != nil {
		a.setError(err)
		return
	}
	a.work("Freezing experiment and rule hashes…", func(ctx context.Context) (commit, error) {
		spec, err := api.FreezeArbitrage.Call(ctx, a.runtime, d)
		return func() {
			v := &a.opportunities
			v.specs = append([]engine.ArbSpec{spec}, slices.DeleteFunc(v.specs, func(other engine.ArbSpec) bool { return other.ID == spec.ID })...)
			v.specID, v.run, v.comparison = spec.ID, nil, nil
			v.mode = "Runs"
			a.compactPane = 1
		}, err
	})
}

func (a *desktop) runArbitrage(resume, checkpoint bool) {
	id := a.opportunities.specID
	options := model.ArbRunOptions{Resume: resume}
	if checkpoint {
		options.StopAfter = 1
	}
	a.workFor("Replaying frozen events…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		out, err := api.RunArbitrage.Call(ctx, a.runtime, api.ArbRunRequest{ID: id, Options: options})
		if err != nil {
			return nil, err
		}
		return a.readRun(ctx, out, 0, true)
	})
}
func (a *desktop) inspectArbitrage() {
	a.openArbRun(a.opportunities.specID, true)
}

func (a *desktop) openArbRun(id string, baseline bool) {
	a.work("Loading run evidence…", func(ctx context.Context) (commit, error) {
		r, err := api.ArbRun.Call(ctx, a.runtime, api.ID{ID: id})
		if baseline && errors.Is(err, api.ErrNotFound) {
			return func() {
				v := &a.opportunities
				v.run, v.comparison = nil, nil
			}, nil
		}
		if err != nil {
			return nil, err
		}
		return a.readRun(ctx, r, 0, baseline)
	})
}
func (a *desktop) readRun(ctx context.Context, r model.ArbRun, offset int, loadComparison bool) (commit, error) {
	p := model.ArbFillPage{}
	var comparison *model.ArbComparison
	var err error
	if r.Report != nil {
		p, err = api.ArbFills.Call(ctx, a.runtime, api.Page{ID: r.RunID, Offset: offset, Limit: 100})
		if err == nil && loadComparison {
			var comp model.ArbComparison
			comp, err = api.ArbComparison.Call(ctx, a.runtime, api.Page{ID: r.Report.SpecID, Limit: arbStressPageSize})
			comparison = &comp
		}
	}
	return func() {
		v := &a.opportunities
		v.run, v.fills, v.fillOffset = &r, p, offset
		a.compactPane = 0
		if offset == 0 {
			v.fillTable = ui.ListState{}
		}
		if loadComparison {
			v.comparison, v.stressOffset = comparison, 0
		}
	}, err
}
func (a *desktop) loadFillPage(offset int) {
	run := *a.opportunities.run
	a.work("Loading recorded fills…", func(ctx context.Context) (commit, error) { return a.readRun(ctx, run, offset, false) })
}
func (a *desktop) stressArbitrage() {
	stress, err := a.opportunities.stressScenario()
	if err != nil {
		a.setError(err)
		return
	}
	id := a.opportunities.specID
	a.workFor("Running paired stress scenario…", 2*time.Minute, func(ctx context.Context) (commit, error) {
		_, err := api.StressArbitrage.Call(ctx, a.runtime, api.ArbStressRequest{ID: id, Scenario: stress})
		if err != nil {
			return nil, err
		}
		comp, err := api.ArbComparison.Call(ctx, a.runtime, api.Page{ID: id, Limit: arbStressPageSize})
		return func() {
			a.opportunities.comparison, a.opportunities.stressOffset = &comp, 0
		}, err
	})
}

func (a *desktop) loadArbStressPage(offset int) {
	id := a.opportunities.specID
	a.work("Loading paired stress results…", func(ctx context.Context) (commit, error) {
		comp, err := api.ArbComparison.Call(ctx, a.runtime, api.Page{ID: id, Offset: offset, Limit: arbStressPageSize})
		return func() {
			a.opportunities.comparison, a.opportunities.stressOffset = &comp, offset
		}, err
	})
}

func (a *desktop) eventPanel(c *ui.Context, fill bool) {
	v := &a.opportunities
	ui.Row(c).Gap(6).Children(func() {
		for _, section := range []string{"Evidence", "Experiment", "Runs"} {
			button(c, section, v.mode == section, a.busy, func() {
				v.mode = section
				if section == "Runs" && v.specID != "" && v.run == nil {
					a.inspectArbitrage()
				}
			})
		}
	})
	if v.mode == "Experiment" {
		a.experimentPanel(c, fill)
		return
	}
	if v.mode == "Runs" {
		a.renderArbRun(c, fill)
		return
	}
	ui.Text(c, tr(c, "Recorded opportunities")).FontSize(20).Bold()
	r := v.report
	if r == nil {
		ui.Text(c, tr(c, "Capture or import an event dataset, then compare its observed books.")).TextColor(muted).Wrap()
		return
	}
	ui.Text(c, fmt.Sprintf("%d events · %s · %s", r.Events, strings.Join(r.Provenance, ", "), time.UnixMilli(r.EndAt).UTC().Format("2006-01-02 15:04 UTC"))).TextColor(muted).Wrap()
	if len(r.Items) == 0 {
		ui.Text(c, tr(c, "No comparable cross-venue books in this dataset")).TextColor(muted).Wrap()
		return
	}
	body := ui.Column(c).Gap(10)
	if fill {
		body = ui.Scroll(c).Grow(1).MinHeight(0)
	}
	body.Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			for _, op := range r.Items {
				ui.Column(c).Background(canvas).Border(1, border).Padding(10).Gap(5).Children(func() {
					spread := "Gross " + op.Gross.String() + " " + op.Quote
					if op.Net != nil {
						spread += "    Net " + op.Net.String() + " " + op.Quote
					}
					ui.Text(c, spread).Bold().Wrap()
					ui.Text(c, fmt.Sprintf("Buy %s @ %s · Sell %s @ %s", op.Buy.Instrument, op.Buy.Price, op.Sell.Instrument, op.Sell.Price)).Wrap()
					ui.Text(c, fmt.Sprintf("Size %s %s · Settle %s", op.Executable, op.Underlying, op.Settle)).TextColor(muted).Wrap()
					button(c, "Draft hypothesis from these books", false, a.busy, func() { a.draftArbitrage(op) })
				})
			}
		})
	})
}

func (a *desktop) renderArbRun(c *ui.Context, fill bool) {
	v := &a.opportunities
	run := v.run
	ui.Text(c, tr(c, "Execution evidence")).FontSize(20).Bold()
	if run == nil {
		ui.Text(c, tr(c, "Select a saved experiment, then inspect or run it.")).TextColor(muted)
		return
	}
	ui.Text(c, fmt.Sprintf("%s · %d applied events", run.Status, run.Applied)).TextColor(muted)
	r := run.Report
	if r == nil {
		ui.Text(c, "Checkpoint saved at "+run.EventCursor).Wrap()
		return
	}
	if run.RunID != v.specID && v.comparison != nil {
		for _, entry := range v.comparison.Scenarios {
			if entry.Outcome != nil && entry.Outcome.SpecID == run.RunID {
				ui.Text(c, arbStressLabel(c, entry)).Bold().Wrap()
				break
			}
		}
		button(c, "Open baseline", false, a.busy, func() { a.openArbRun(v.specID, false) })
	}
	pnl := "Unavailable"
	if r.PnL.Net != nil && r.PnL.Currency != nil {
		pnl = r.PnL.Net.String() + " " + *r.PnL.Currency
	}
	ui.Row(c).Gap(12).Children(func() {
		ui.Text(c, "Net P&L  "+pnl).FontSize(22).Bold()
		if r.PnL.Reconciled {
			ui.Text(c, tr(c, "Reconciled")).TextColor(green)
		}
	})
	ui.Scroll(c).MaxHeight(245).Label(tr(c, "Run evidence and risks")).Children(func() {
		ui.Column(c).Gap(5).Children(func() {
			if r.PnL.Note != nil {
				ui.Text(c, *r.PnL.Note).TextColor(amber).Wrap()
			}
			ui.Text(c, fmt.Sprintf("Evidence %s · %s · funding %s (%d settlements)", r.Evidence.State, strings.Join(r.Evidence.Provenance, ", "), r.Evidence.Funding, r.FundingEvents)).Wrap().TextColor(muted)
			if len(r.Evidence.Unavailable) > 0 {
				ui.Text(c, strings.Join(r.Evidence.Unavailable, " · ")).Wrap().TextColor(muted)
			}
			for _, l := range r.Legs {
				ui.Text(c, fmt.Sprintf("%s · %s / %s · %s · %d late", l.ID, l.Filled, l.Requested, l.Status, l.Late)).Wrap()
				if len(l.Reasons) > 0 {
					ui.Text(c, strings.Join(l.Reasons, " · ")).TextColor(muted).Wrap()
				}
			}
			for _, currency := range slices.Sorted(maps.Keys(r.PnL.ByCurrency)) {
				flow := r.PnL.ByCurrency[currency]
				ui.Text(c, fmt.Sprintf("%s · price P&L %s · fees %s · funding %s · slippage %s",
					currency, flow.Prices, flow.Fees, flow.Funding, flow.Slippage)).Wrap()
			}
			for _, account := range r.Accounts {
				ui.Text(c, fmt.Sprintf("%s · %s %s cash", account.Account, account.Cash, account.Currency)).Wrap()
			}
			for _, underlying := range slices.Sorted(maps.Keys(r.Risk.ByUnderlying)) {
				risk := r.Risk.ByUnderlying[underlying]
				ui.Text(c, fmt.Sprintf("%s · peak unmatched %s · residual %s · %d ms exposed",
					underlying, risk.Net, r.Residual[underlying], risk.NakedMS)).Wrap()
			}
			for _, condition := range r.Findings {
				label := condition.Code + " · " + condition.Detail
				if condition.Observed != nil {
					label += " " + condition.Observed.String()
				}
				ui.Text(c, label).Wrap().TextColor(muted)
			}
			for _, breach := range r.Risk.Breaches {
				ui.Text(c, breach).Wrap().TextColor(amber)
			}
		})
	})
	if run.RunID == v.specID && v.comparison != nil {
		a.arbStressResults(c)
	}
	columns := []ui.TableColumn{{Title: "Instrument", Width: 150, Frozen: true}, {Title: "Side", Width: 55}, {Title: "Quantity", Width: 75, Align: ui.End}, {Title: "Price", Width: 90, Align: ui.End}, {Title: "Fee", Width: 72, Align: ui.End}, {Title: "Recorded event", Width: 220}}
	table := ui.Table(c, &v.fillTable, columns, len(v.fills.Items), func(row, col int) {
		f := v.fills.Items[row]
		value := []string{f.Instrument, f.Side, f.Quantity.String(), f.Price.String(), f.Fee.String(), f.Source}[col]
		ui.Text(c, value).FontSize(12).Tooltip(value)
	}).Label(tr(c, "Ordered fill evidence")).MinHeight(142)
	if fill {
		table.Grow(1)
	} else {
		table.Height(290)
	}
	ui.Row(c).Gap(6).Children(func() {
		button(c, "Earlier fills", false, a.busy || v.fillOffset == 0, func() { a.loadFillPage(max(0, v.fillOffset-100)) })
		button(c, "Later fills", false, a.busy || v.fills.Next == nil, func() { a.loadFillPage(*v.fills.Next) })
		id := ui.Button(c, tr(c, "Copy outcome ID"))
		if id.Clicked() {
			c.WriteClipboardThen(r.OutcomeID, func(err error) { a.feedback("Copied outcome ID", err) })
		}
	})
}

func arbExperimentLabel(id, label string) string {
	label, _, _ = strings.Cut(strings.TrimSpace(label), "\n")
	if len(label) > 48 {
		end := 48
		for !utf8.RuneStart(label[end]) {
			end--
		}
		label = label[:end] + "…"
	}
	hash := strings.TrimPrefix(id, "sha256:")
	return label + " · " + hash[:min(12, len(hash))]
}

func arbStressLabel(c *ui.Context, entry model.ArbStressResult) string {
	label := arbExperimentLabel(entry.Outcome.SpecID, entry.Scenario.Label)
	delta := tr(c, "Unavailable")
	if entry.Delta != nil {
		delta = entry.Delta.String()
	}
	return label + " · Δ " + delta
}

func (a *desktop) arbStressResults(c *ui.Context) {
	v := &a.opportunities
	comparison := v.comparison
	labels := []string{tr(c, "Choose a stress result")}
	ids := []string{""}
	for _, entry := range comparison.Scenarios {
		if entry.Outcome != nil {
			labels = append(labels, arbStressLabel(c, entry))
			ids = append(ids, entry.Outcome.SpecID)
		}
	}
	if len(ids) > 1 {
		selected := labels[0]
		ui.Select(c, &selected, labels).Label(tr(c, "Paired stress results")).Disabled(a.busy)
		if i := slices.Index(labels, selected); i > 0 {
			a.openArbRun(ids[i], false)
		}
	}
	if v.stressOffset > 0 || comparison.Next != nil {
		ui.Row(c).Gap(6).Children(func() {
			button(c, "Previous stress results", false, a.busy || v.stressOffset == 0, func() { a.loadArbStressPage(v.stressOffset - arbStressPageSize) })
			if comparison.Next != nil {
				button(c, "Next stress results", false, a.busy, func() { a.loadArbStressPage(*comparison.Next) })
			}
		})
	}
}

func (a *desktop) eventInspector(c *ui.Context) {
	v := &a.opportunities
	if v.mode == "Experiment" {
		ui.Text(c, tr(c, "Frozen research inputs")).Bold().FontSize(16)
		ui.Text(c, tr(c, "Freezing records the selected events, exact instrument rules and execution assumptions.")).Wrap().TextColor(muted)
		return
	}
	if v.mode == "Runs" {
		ui.Text(c, tr(c, "Baseline experiments")).FontSize(16).Bold().Role(ui.RoleHeading)
		if len(v.specs) > 0 {
			labels := make([]string, len(v.specs))
			var selected string
			for i, spec := range v.specs {
				labels[i] = arbExperimentLabel(spec.ID, spec.Hypothesis)
				if spec.ID == v.specID {
					selected = labels[i]
				}
			}
			before := selected
			ui.Select(c, &selected, labels).Label(tr(c, "Baseline experiment")).Disabled(a.busy)
			if i := slices.Index(labels, selected); i >= 0 && selected != before {
				v.specID, v.run, v.comparison = v.specs[i].ID, nil, nil
				a.inspectArbitrage()
			}
		}
		disabled := a.busy || v.specID == ""
		if v.run == nil {
			button(c, "Run experiment", true, disabled, func() { a.runArbitrage(false, false) })
			button(c, "Pause after one event", false, disabled, func() { a.runArbitrage(false, true) })
		} else if v.run.Status == "paused" || v.run.Status == "running" {
			button(c, "Resume checkpoint", true, disabled, func() { a.runArbitrage(true, false) })
		}
		button(c, "Inspect saved run", false, disabled, func() {
			if v.run != nil && v.run.RunID != v.specID {
				a.openArbRun(v.run.RunID, false)
			} else {
				a.inspectArbitrage()
			}
		})
		button(c, "Refresh experiments", false, a.busy, a.refreshArbitrage)
		button(c, "Copy experiment ID", false, disabled, func() {
			id := v.specID
			if v.run != nil {
				id = v.run.RunID
			}
			c.WriteClipboardThen(id, func(err error) { a.feedback("Copied experiment ID", err) })
		})
		if v.run != nil && v.run.RunID == v.specID && v.run.Report != nil {
			a.stressInputs(c)
		}
		return
	}
	ui.Text(c, tr(c, "Recorded datasets")).FontSize(16).Bold()
	button(c, "Refresh datasets", false, a.busy, a.refreshArbitrage)
	button(c, "Import event JSON…", false, a.busy, a.importEvidenceFile)
	field(c, "Optional derivative instrument", &v.derivative, a.busy)
	field(c, "Capture duration (seconds)", &v.duration, a.busy)
	button(c, "Capture "+a.selection().Symbol, true, a.busy, a.captureArbitrage)
	if len(v.datasets) > 0 {
		labels := make([]string, len(v.datasets))
		current := ""
		for i, d := range v.datasets {
			hash := strings.TrimPrefix(d.ID, "sha256:")
			labels[i] = fmt.Sprintf("%s · %d · %s", time.UnixMilli(d.EndAt).UTC().Format("Jan 02 15:04"), d.Events, hash[:min(7, len(hash))])
			if d.ID == v.selected {
				current = labels[i]
			}
		}
		before := current
		ui.Select(c, &current, labels).Label(tr(c, "Recorded dataset")).Disabled(a.busy)
		if i := slices.Index(labels, current); before != current && i >= 0 {
			v.selected, v.report = v.datasets[i].ID, nil
		}
		if index := slices.IndexFunc(v.datasets, func(d model.ArbDataset) bool { return d.ID == v.selected }); index >= 0 {
			d := v.datasets[index]
			label := strings.Join(d.Quality.Provenance, ", ")
			if !d.Quality.Usable {
				label += " · quality check failed"
			}
			ui.Text(c, label).Wrap().TextColor(muted)
		}
		field(c, "Buy taker fee (%)", &v.buyFee, a.busy)
		field(c, "Sell taker fee (%)", &v.sellFee, a.busy)
		button(c, "Compare observed books", true, a.busy || v.selected == "", a.analyzeEvents)
	}
}
