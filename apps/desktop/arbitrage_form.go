package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/egoist/mygo/ui"
	"github.com/shopspring/decimal"
)

type experimentForm struct {
	model                  *engine.ArbDraft
	hypothesis             string
	funding, fees, slip    string
	delay, exposure, naked string
	quantity, capital      []string
	advanced               bool
}

func newExperimentForm(d engine.ArbDraft) experimentForm {
	f := experimentForm{model: &d, hypothesis: d.Hypothesis, exposure: d.Policy.MaxExposure.String(),
		funding: d.Evidence.Funding, fees: d.Execution.Taker.Shift(2).String(), slip: d.Execution.Slippage.Shift(2).String(),
		delay: strconv.FormatInt(d.Execution.OrderDelay, 10), naked: strconv.FormatInt(d.Policy.MaxNakedMS, 10)}
	for _, leg := range d.Legs {
		f.quantity = append(f.quantity, leg.Quantity.String())
	}
	for _, acc := range d.Capital {
		f.capital = append(f.capital, acc.Amount.String())
	}
	return f
}

func (f experimentForm) draft(raw string) (engine.ArbDraft, error) {
	if f.advanced {
		return readStrict[engine.ArbDraft](strings.NewReader(raw))
	}
	if f.model == nil {
		return engine.ArbDraft{}, errors.New("draft an experiment from comparable books")
	}
	d := *f.model
	d.Hypothesis, d.Evidence.Funding = strings.TrimSpace(f.hypothesis), f.funding
	fee, err := optionalFee(f.fees)
	if err != nil {
		return d, fmt.Errorf("taker fee: %w", err)
	}
	slip, err := optionalFee(f.slip)
	if err != nil {
		return d, fmt.Errorf("slippage: %w", err)
	}
	d.Execution.Taker, d.Execution.Slippage = decimal.Zero, decimal.Zero
	if fee != nil {
		d.Execution.Taker = *fee
	}
	if slip != nil {
		d.Execution.Slippage = *slip
	}
	for _, x := range []struct {
		input, name string
		dest        *int64
	}{{f.delay, "order delay", &d.Execution.OrderDelay}, {f.naked, "maximum exposure time", &d.Policy.MaxNakedMS}} {
		value, err := strconv.ParseInt(strings.TrimSpace(x.input), 10, 64)
		if err != nil || value < 0 {
			return d, fmt.Errorf("%s must be a nonnegative integer in milliseconds", x.name)
		}
		*x.dest = value
	}
	limit, err := decimal.NewFromString(strings.TrimSpace(f.exposure))
	if err != nil || limit.Sign() < 0 {
		return d, errors.New("maximum unmatched quantity must be nonnegative")
	}
	d.Policy.MaxExposure = limit
	d.Legs, d.Capital = slices.Clone(d.Legs), slices.Clone(d.Capital)
	for i := range d.Capital {
		account := &d.Capital[i]
		q, err := positiveDecimal(f.capital[i])
		if err != nil {
			return d, fmt.Errorf("%s opening cash: %w", account.Account, err)
		}
		account.Amount = q
	}
	for i := range d.Legs {
		leg := &d.Legs[i]
		q, err := positiveDecimal(f.quantity[i])
		if err != nil {
			return d, fmt.Errorf("%s leg quantity: %w", leg.ID, err)
		}
		leg.Quantity = q
		for j, account := range d.Capital {
			if leg.Side != "sell" || account.Account != leg.Account {
				continue
			}
			inventory := slices.Clone(account.Inventory)
			for k := range inventory {
				if inventory[k].Instrument == leg.Instrument {
					inventory[k].Quantity = q
				}
			}
			d.Capital[j].Inventory = inventory
		}
	}
	return d, nil
}

func (a *desktop) experimentPanel(c *ui.Context, fill bool) {
	v := &a.opportunities
	f := &v.form
	ui.Text(c, tr(c, "Experiment setup")).Role(ui.RoleHeading).FontSize(20).Bold()
	if f.model == nil && !f.advanced {
		ui.Text(c, tr(c, "Choose comparable books in Evidence to start an experiment.")).Wrap().TextColor(muted)
		button(c, "Open recorded evidence", true, a.busy, func() { v.mode = "Evidence" })
		button(c, "Enter advanced JSON", false, a.busy, func() { f.advanced = true })
		return
	}
	if f.advanced {
		editor := ui.TextArea(c, &v.draft).Label(tr(c, "Experiment JSON")).Font("monospace").MinHeight(180).Disabled(a.busy)
		if fill {
			editor.Grow(1)
		} else {
			editor.Height(330)
		}
		button(c, "Freeze experiment", true, a.busy || strings.TrimSpace(v.draft) == "", a.freezeArbitrage)
		button(c, "Return to form", false, a.busy, func() {
			if f.model == nil {
				f.advanced = false
				return
			}
			d, err := f.draft(v.draft)
			if err != nil {
				a.setError(err)
				return
			}
			// Keep advanced-only inputs such as order types and settlement rules.
			v.form = newExperimentForm(d)
		})
		return
	}
	layout := ui.Column(c)
	if fill {
		layout = ui.Scroll(c).Grow(1).MinHeight(0)
	}
	layout.Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			field(c, "Research hypothesis", &f.hypothesis, a.busy)
			for i, leg := range f.model.Legs {
				ui.Text(c, tr(c, leg.Side)+" · "+leg.Instrument).Bold().Wrap()
				field(c, "Quantity in instrument units", &f.quantity[i], a.busy)
			}
			for i, account := range f.model.Capital {
				field(c, tr(c, "Opening cash")+" · "+account.Account+" "+account.Currency, &f.capital[i], a.busy)
			}
			field(c, "Taker fee (%)", &f.fees, a.busy)
			field(c, "Slippage (%)", &f.slip, a.busy)
			field(c, "Order delay (ms)", &f.delay, a.busy)
			field(c, "Maximum unmatched quantity", &f.exposure, a.busy)
			field(c, "Maximum exposure time (ms)", &f.naked, a.busy)
		})
	})
	ui.Row(c).Gap(8).Children(func() {
		button(c, "Freeze experiment", true, a.busy, a.freezeArbitrage)
		button(c, "Edit advanced JSON", false, a.busy, func() {
			d, err := f.draft("")
			if err != nil {
				a.setError(err)
				return
			}
			raw, err := json.MarshalIndent(d, "", "  ")
			if err != nil {
				a.setError(err)
				return
			}
			v.draft, f.advanced = string(raw), true
		})
	})
}

func (a *desktop) stressInputs(c *ui.Context) {
	v := &a.opportunities
	modes := []string{"Reduce available depth", "Increase order delay", "Set taker fee"}
	if !slices.Contains(modes, v.stressMode) {
		v.stressMode, v.stressValue = modes[0], "50"
	}
	index := slices.Index(modes, v.stressMode)
	display := make([]string, len(modes))
	for i := range modes {
		display[i] = tr(c, modes[i])
	}
	selected := display[index]
	ui.Text(c, tr(c, "Stress test")).FontSize(15).Bold()
	ui.Select(c, &selected, display).Label(tr(c, "Stress scenario")).Disabled(a.busy)
	if i := slices.Index(display, selected); i >= 0 && i != index {
		v.stressMode, v.stressValue, index = modes[i], []string{"50", "250", "0.20"}[i], i
	}
	field(c, []string{"Available depth (%)", "Additional delay (ms)", "Taker fee (%)"}[index], &v.stressValue, a.busy)
	button(c, "Compare with baseline", false, a.busy || strings.TrimSpace(v.stressValue) == "", a.stressArbitrage)
}

func (v opportunityView) stressScenario() (engine.ArbStress, error) {
	raw := strings.TrimSpace(v.stressValue)
	switch v.stressMode {
	case "Reduce available depth":
		n, err := parseRequired(raw, "available depth", 1)
		if err != nil || n < 0 || n > 100 {
			return engine.ArbStress{}, errors.New("available depth must be between 0% and 100%")
		}
		pct := decimal.NewFromFloat(n).Shift(-2)
		return engine.ArbStress{Label: "Depth " + raw + "%", Fraction: &pct}, nil
	case "Increase order delay":
		i := slices.IndexFunc(v.specs, func(s engine.ArbSpec) bool { return s.ID == v.specID })
		add, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || add <= 0 || add > 120_000 || i < 0 {
			return engine.ArbStress{}, errors.New("additional delay must be 1–120000 milliseconds")
		}
		delay := v.specs[i].Execution.OrderDelay + add
		return engine.ArbStress{Label: "Delay +" + raw + " ms", Delay: &delay}, nil
	case "Set taker fee":
		pct, err := optionalFee(raw)
		if err != nil || pct == nil {
			return engine.ArbStress{}, errors.New("taker fee must be between 0% and 10%")
		}
		return engine.ArbStress{Label: "Taker fee " + raw + "%", Taker: pct}, nil
	default:
		return engine.ArbStress{}, errors.New("choose a stress scenario")
	}
}
