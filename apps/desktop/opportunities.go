package main

import (
	"context"
	"database/sql"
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

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/shopspring/decimal"
)

type opportunityView struct {
	stressMode, stressValue   string
	form                      experimentForm
	selected, buyFee, sellFee string
	derivative, duration      string
	datasets                  []store.ArbDataset
	report                    *store.OpportunityReport
	specs                     []engine.ArbSpec
	specID, draft             string
	mode                      string
	run                       *store.ArbRun
	fills                     store.ArbFillPage
	comparison                *store.ArbComparison
	fillOffset                int
	fillTable                 ui.ListState
}

func (a *desktop) refreshArbitrage() {
	a.work("Loading local evidence…", func(ctx context.Context) (commit, error) {
		datasets, err := a.service.DB.ArbDatasets(ctx)
		if err != nil {
			return nil, err
		}
		specs, err := a.service.DB.ArbSpecs(ctx)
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
	input := workstation.CaptureInput{Spot: &m, Derivative: strings.TrimSpace(v.derivative), DurationMS: dur * 1000}
	a.work("Recording public event evidence…", func(ctx context.Context) (commit, error) {
		out, err := a.service.Capture(ctx, input)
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

func prependDataset(list []store.ArbDataset, d store.ArbDataset) []store.ArbDataset {
	return append([]store.ArbDataset{d}, slices.DeleteFunc(slices.Clone(list), func(item store.ArbDataset) bool { return item.ID == d.ID })...)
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
	a.work("Importing recorded event file…", func(ctx context.Context) (commit, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		events, rules, err := store.DecodeArbEvidence(f)
		if err != nil {
			return nil, err
		}
		meta, err := a.service.DB.SaveArbEvidence(ctx, events, rules)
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
	a.work("Comparing observed executable depth…", func(ctx context.Context) (commit, error) {
		report, err := a.service.DB.RecordedOpportunities(ctx, v.selected, buy, sell)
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
		meta, _, err := a.service.DB.ArbDataset(ctx, id)
		if err != nil {
			return nil, err
		}
		d := engine.ArbDraft{
			Hypothesis: "Test whether the recorded cross-venue spread survives independent fills and explicit costs.",
			DatasetID:  id, Execution: engine.ArbExecution{ID: "event-book-queue", Version: "2", Queue: "trade-through"},
			Policy:   engine.ArbPolicy{FailurePolicy: "hold-and-flag", MaxExposure: op.Executable, MaxNakedMS: 30_000, CountPending: true},
			Terminal: "leave-open", Evidence: engine.ArbEvidence{Instruments: "observed", Funding: "missing", FX: "observed", Depth: "observed"},
			Conditions: []engine.ArbCondition{{Code: "nonpositive-net", Description: "Net result is nonpositive", Metric: "netPnl", Comparator: "<=", Threshold: decimal.Zero}},
		}
		d.Evidence.Dataset = meta.Quality.Provenance[0]
		if !meta.Quality.HasDepth {
			d.Evidence.Depth = "missing"
		}
		if meta.Quality.Funding > 0 {
			d.Evidence.Funding = "observed"
		}
		for _, leg := range []struct {
			e    engine.OpportunityLeg
			side string
		}{{op.Buy, "buy"}, {op.Sell, "sell"}} {
			rules, err := a.service.DB.ArbRules(ctx, leg.e.Instrument)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(rules, func(r store.PublishedRule) bool { return engine.RuleVisible(r.Rule, meta.StartAt) })
			if i < 0 {
				return nil, fmt.Errorf("no rule visible at the sample start for %s", leg.e.Instrument)
			}
			r := rules[i].Rule
			step := r.QuantityStep
			if step.IsZero() {
				step = decimal.New(1, -12)
			}
			lots, _ := op.Executable.QuoRem(r.Multiplier.Mul(step), 0)
			qty := lots.Mul(step)
			d.InstrumentKeys = append(d.InstrumentKeys, r.Key)
			d.Legs = append(d.Legs, engine.ArbLeg{ID: leg.side, Account: r.Venue, Instrument: r.Key, Side: leg.side, Quantity: qty, OrderType: "market"})
			capital := engine.ArbCapital{Account: r.Venue, Venue: r.Venue, Currency: r.Settle, Amount: decimal.NewFromInt(10_000)}
			if leg.side == "sell" && r.MarketType == "spot" {
				capital.Inventory = []engine.ArbInventory{{Instrument: r.Key, Quantity: qty, Basis: leg.e.Price}}
			}
			d.Capital = append(d.Capital, capital)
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
		spec, err := a.service.DB.FreezeArb(ctx, d)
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
	options := store.ArbRunOptions{Resume: resume}
	if checkpoint {
		options.StopAfter = 1
	}
	a.work("Replaying frozen events…", func(ctx context.Context) (commit, error) {
		out, err := a.service.DB.RunArb(ctx, id, options)
		if err != nil {
			return nil, err
		}
		return a.readRun(ctx, out, 0)
	})
}
func (a *desktop) inspectArbitrage() {
	id := a.opportunities.specID
	a.work("Loading run evidence…", func(ctx context.Context) (commit, error) {
		r, err := a.service.DB.ArbRun(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return func() { a.opportunities.run = nil }, nil
		}
		if err != nil {
			return nil, err
		}
		return a.readRun(ctx, r, 0)
	})
}
func (a *desktop) readRun(ctx context.Context, r store.ArbRun, offset int) (commit, error) {
	p := store.ArbFillPage{}
	var comparison *store.ArbComparison
	var err error
	if r.Report != nil {
		p, err = a.service.DB.ArbFills(ctx, r.RunID, offset, 100)
		if offset == 0 && err == nil {
			comp, err := a.service.DB.ArbComparison(ctx, r.Report.SpecID, 0, 20)
			if err == nil {
				comparison = &comp
			}
		}
	}
	return func() {
		v := &a.opportunities
		v.run, v.fills, v.fillOffset = &r, p, offset
		a.compactPane = 0
		if offset == 0 {
			v.fillTable = ui.ListState{}
			v.comparison = comparison
		}
	}, err
}
func (a *desktop) loadFillPage(offset int) {
	run := *a.opportunities.run
	a.work("Loading recorded fills…", func(ctx context.Context) (commit, error) { return a.readRun(ctx, run, offset) })
}
func (a *desktop) stressArbitrage() {
	stress, err := a.opportunities.stressScenario()
	if err != nil {
		a.setError(err)
		return
	}
	id := a.opportunities.specID
	a.work("Running paired stress scenario…", func(ctx context.Context) (commit, error) {
		out, err := a.service.DB.RunArbStress(ctx, id, stress)
		if err != nil {
			return nil, err
		}
		comp, err := a.service.DB.ArbComparison(ctx, out.Outcome.SpecID, 0, 20)
		return func() { a.opportunities.comparison = &comp }, err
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
	if v.comparison != nil && len(v.comparison.Scenarios) > 0 {
		ui.Scroll(c).MaxHeight(105).Label(tr(c, "Paired stress results")).Children(func() {
			for _, entry := range v.comparison.Scenarios {
				delta := "Unavailable"
				if entry.Delta != nil {
					delta = entry.Delta.String()
				}
				ui.Text(c, "Stress · "+entry.Scenario.Label+" · Δ "+delta).Wrap()
			}
		})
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

func (a *desktop) eventInspector(c *ui.Context) {
	v := &a.opportunities
	if v.mode == "Experiment" {
		ui.Text(c, tr(c, "Frozen research inputs")).Bold().FontSize(16)
		ui.Text(c, tr(c, "Freezing records the selected events, exact instrument rules and execution assumptions.")).Wrap().TextColor(muted)
		return
	}
	if v.mode == "Runs" {
		ui.Text(c, tr(c, "Saved experiments")).FontSize(16).Bold()
		for _, spec := range v.specs {
			hash := strings.TrimPrefix(spec.ID, "sha256:")
			label := spec.Hypothesis + " · " + hash[:min(7, len(hash))]
			if spec.Stress != nil {
				label = spec.Stress.Label + " · " + hash[:min(7, len(hash))]
			}
			button(c, label, spec.ID == v.specID, a.busy, func() {
				v.specID, v.run, v.comparison = spec.ID, nil, nil
				a.inspectArbitrage()
			})
		}
		disabled := a.busy || v.specID == ""
		if v.run == nil {
			button(c, "Run experiment", true, disabled, func() { a.runArbitrage(false, false) })
			button(c, "Pause after one event", false, disabled, func() { a.runArbitrage(false, true) })
		} else if v.run.Status == "paused" || v.run.Status == "running" {
			button(c, "Resume checkpoint", true, disabled, func() { a.runArbitrage(true, false) })
		}
		button(c, "Inspect saved run", false, disabled, a.inspectArbitrage)
		if v.run != nil && v.run.Report != nil {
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
		if index := slices.IndexFunc(v.datasets, func(d store.ArbDataset) bool { return d.ID == v.selected }); index >= 0 {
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
