package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/egoist/mygo/ui"
	"github.com/shopspring/decimal"
)

type sharedView struct {
	side, quantity, limit string
	account               *engine.SpotAccount
}

func (a *desktop) openShared() {
	m := a.market
	if m != a.selection() {
		return
	}
	_, quote, _ := strings.Cut(m.Symbol, "/")
	a.work("Opening Paper account…", func(ctx context.Context) (commit, error) {
		acc, err := api.OpenSpot.Call(ctx, a.runtime, api.SpotAccountRequest{Exchange: m.Exchange, Quote: quote})
		return func() {
			a.shared.account = &acc
			a.status = fmt.Sprintf("Paper account opened · %s %s", acc.Balances[quote].Available(), quote)
		}, err
	})
}

func (a *desktop) prepareSpot() {
	m := a.market
	if m != a.selection() || a.shared.account == nil {
		return
	}
	quantity, err := positiveDecimal(a.shared.quantity)
	if err != nil {
		a.setError(err)
		return
	}
	var protection *decimal.Decimal
	if strings.TrimSpace(a.shared.limit) != "" {
		price, err := positiveDecimal(a.shared.limit)
		if err != nil {
			a.setError(err)
			return
		}
		protection = &price
	}
	side := a.shared.side
	a.work("Checking instrument and public price…", func(ctx context.Context) (commit, error) {
		p, err := api.PrepareSpot.Call(ctx, a.runtime, api.PrepareSpotRequest{Market: m, Side: side, Quantity: quantity, Protection: protection})
		return func() { a.ticketPreview = &p }, err
	})
}

func (a *desktop) inspectorSwitcher(c *ui.Context) {
	labels := []string{"Ticket", "Depth"}
	selected := max(0, slices.Index(labels, a.inspectorTab))
	before := a.inspectorTab
	ui.Tabs(c, &selected, tr(c, labels[0]), tr(c, labels[1])).Label(tr(c, "Inspector"))
	a.inspectorTab = labels[selected]
	if before != "Depth" && a.inspectorTab == "Depth" && a.market == a.selection() &&
		(a.marketTools.depthMarket != a.market || a.marketTools.bookAt.IsZero()) {
		a.loadDepth()
	}
}

func (a *desktop) sharedTicket(c *ui.Context) {
	if a.market != a.selection() || a.market.Exchange == "" {
		ui.Text(c, tr(c, "Apply the market selection to use its order ticket.")).TextColor(muted).Wrap()
		return
	}
	acc := a.shared.account
	if acc == nil {
		ui.Text(c, tr(c, "Each venue and settlement currency has a Paper account. Opening one credits 10,000 simulated units.")).TextColor(muted).Wrap()
		button(c, "Open Paper account", true, a.busy, a.openShared)
		return
	}
	base, quote, _ := strings.Cut(a.market.Symbol, "/")
	ui.Text(c, fmt.Sprintf("%s %s", acc.Balances[quote].Available(), quote)).FontSize(23).Bold()
	ui.Text(c, fmt.Sprintf("%s    ·    %s %s", tr(c, "Available cash"), acc.Balances[base].Available(), base)).Wrap().TextColor(muted)
	if p := a.ticketPreview; p != nil && p.Market.Exchange == a.market.Exchange && p.Market.Symbol == a.market.Symbol {
		a.previewCard(c, *p)
		return
	}
	index := 0
	if a.shared.side == "sell" {
		index = 1
	}
	ui.Tabs(c, &index, tr(c, "Buy"), tr(c, "Sell")).Label(tr(c, "Order side"))
	side := []string{"buy", "sell"}[index]
	if side != a.shared.side {
		a.shared.side, a.shared.limit = side, ""
	}
	field(c, "Base quantity", &a.shared.quantity, a.busy)
	if side == "sell" {
		button(c, "Use available position", false, a.busy || acc.Balances[base].Available().Sign() <= 0, func() {
			a.shared.quantity = acc.Balances[base].Available().String()
		})
	}
	label := "Highest buy price (optional)"
	if side == "sell" {
		label = "Lowest sell price (optional)"
	}
	ui.Text(c, tr(c, label)).FontSize(12).TextColor(muted)
	limit := ui.TextInput(c, &a.shared.limit).Label(tr(c, label)).Placeholder(tr(c, "Use quoted price")).Disabled(a.busy)
	disabled := a.busy || strings.TrimSpace(a.shared.quantity) == "" || side == "sell" && acc.Balances[base].Available().Sign() <= 0
	if limit.Submitted() && !disabled {
		a.prepareSpot()
	}
	button(c, "Review order", true, disabled, a.prepareSpot)
	orderShown := 0
	for i := len(acc.Orders) - 1; i >= 0 && orderShown < 3; i-- {
		o := acc.Orders[i]
		if o.Symbol == a.market.Symbol && o.Fill != nil {
			if orderShown == 0 {
				ui.Text(c, tr(c, "Recent fills")).Bold()
			}
			ui.Text(c, fmt.Sprintf("%s %s @ %s", tr(c, o.Side), o.Fill.Quantity, o.Fill.Price)).Wrap().TextColor(muted)
			orderShown++
		}
	}
}

func (a *desktop) loadAccounts() {
	a.work("Loading Paper accounts…", func(ctx context.Context) (commit, error) {
		view, err := api.Accounts.Call(ctx, a.runtime, api.Empty{})
		return func() { a.accounts, a.previews = view.Accounts, view.Previews }, err
	})
}

func (a *desktop) renderAccounts(c *ui.Context) {
	ui.Text(c, tr(c, "Paper accounts")).Bold().FontSize(18).Role(ui.RoleHeading)
	button(c, "Refresh accounts", false, a.busy, a.loadAccounts)
	if len(a.accounts.Spot)+len(a.accounts.Contracts) == 0 {
		ui.Text(c, tr(c, "Open a Paper account from its order ticket.")).TextColor(muted).Wrap()
	}
	for _, acc := range a.accounts.Spot {
		ui.Text(c, acc.Exchange+" · "+acc.Quote).TextColor(cyan).Bold()
		for _, asset := range slices.Sorted(maps.Keys(acc.Balances)) {
			b := acc.Balances[asset]
			if b.Total.Sign() > 0 {
				ui.Text(c, b.Available().String()+" "+asset).Wrap()
			}
		}
	}
	for _, acc := range a.accounts.Contracts {
		ui.Text(c, acc.Venue+" · "+acc.Settle).TextColor(cyan).Bold()
		ui.Text(c, acc.Available.String()+" "+acc.Settle+" · "+tr(c, "Available cash")).Wrap()
		for _, p := range acc.Positions {
			ui.Text(c, fmt.Sprintf("%s · %s %s · %s %s", p.Instrument.NativeID, p.Side, p.Quantity, p.Margin, acc.Settle)).Wrap().TextColor(muted)
		}
	}
	ui.Box(c).Height(1).Background(border)
	ui.Text(c, tr(c, "Orders awaiting review")).Bold().Role(ui.RoleHeading)
	if len(a.previews) == 0 {
		ui.Text(c, tr(c, "Orders prepared in the app or through MCP appear here.")).Wrap().TextColor(muted)
	}
	for _, p := range a.previews {
		a.previewCard(c, p)
	}
}
