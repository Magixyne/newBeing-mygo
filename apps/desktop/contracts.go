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
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/shopspring/decimal"
)

type contractView struct {
	kind, filter, selected                      string
	products                                    []engine.Instrument
	active                                      *engine.Instrument
	quote                                       *engine.ContractQuote
	history                                     market.History
	account                                     *engine.ContractAccount
	lastFill                                    *engine.ContractFill
	capital, qty, limit, leverage, side, action string
}

func newContractView() contractView {
	return contractView{kind: "perpetual", filter: "BTC", capital: "10000", qty: "1", leverage: "1", side: "long", action: "open"}
}

func (a *desktop) findContracts() {
	kind, filter := a.contracts.kind, a.contracts.filter
	a.work("Searching native instruments…", func(ctx context.Context) (commit, error) {
		feed, err := a.service.Contracts(ctx)
		if err != nil {
			return nil, err
		}
		items, partial := feed.Instruments(ctx, kind, filter)
		if err := a.service.DB.LiveAllowed(ctx); err != nil {
			return nil, err
		}
		return func() {
			a.contracts.products = items
			a.contracts.selected = ""
			if len(items) > 0 {
				a.contracts.selected = items[0].ID
			}
			if active := a.contracts.active; active != nil && slices.ContainsFunc(items, func(i engine.Instrument) bool { return i.ID == active.ID }) {
				a.contracts.selected = active.ID
			}
			if partial != nil {
				a.setError(partial)
			}
		}, nil
	})
}

func (a *desktop) loadContract() {
	id := a.contracts.selected
	idx := slices.IndexFunc(a.contracts.products, func(i engine.Instrument) bool { return i.ID == id })
	if idx < 0 {
		return
	}
	i := a.contracts.products[idx]
	a.work("Loading native contract…", func(ctx context.Context) (commit, error) {
		feed, err := a.service.Contracts(ctx)
		if err != nil {
			return nil, err
		}
		type hist struct {
			history market.History
			err     error
		}
		candles := make(chan hist, 1)
		go func() {
			if i.Kind == "option" {
				candles <- hist{}
				return
			}
			h, e := feed.ContractHistory(ctx, i)
			candles <- hist{h, e}
		}()
		q, quoteErr := feed.ContractQuote(ctx, i)
		account, accountErr := a.service.DB.ContractAccount(ctx, i.Venue, i.Settle)
		history := <-candles
		if err := a.service.DB.LiveAllowed(ctx); err != nil {
			return nil, err
		}
		return func() {
			v := &a.contracts
			if v.active == nil || v.active.ID != id {
				v.history, v.lastFill, v.limit = market.History{}, nil, ""
				v.action, v.side, v.leverage = "open", "long", "1"
			}
			v.active, v.account = &i, account
			v.quote = nil
			if history.err == nil {
				v.history = history.history
			}
			if quoteErr == nil {
				v.quote = &q
			}
			if err := errors.Join(quoteErr, history.err, accountErr); err != nil {
				a.setError(err)
			}
		}, nil
	})
}

func (a *desktop) openContractAccount() {
	i := *a.contracts.active
	capital, err := positiveDecimal(a.contracts.capital)
	if err != nil {
		a.setError(err)
		return
	}
	a.work("Opening isolated Paper account…", func(ctx context.Context) (commit, error) {
		account, err := a.service.DB.OpenContractAccount(ctx, i.Venue, i.Settle, capital)
		return func() { a.contracts.account = &account }, err
	})
}

func (a *desktop) contractOrder() {
	v := a.contracts
	i := *v.active
	quantity, err := positiveDecimal(v.qty)
	if err != nil {
		a.setError(err)
		return
	}
	buy := v.action == "open" && v.side == "long" || v.action == "close" && v.side == "short"
	limit, err := positiveDecimal(v.limit)
	if strings.TrimSpace(v.limit) == "" && v.quote != nil {
		limit, err = v.quote.Bid, nil
		if buy {
			limit = v.quote.Ask
		}
	}
	if err != nil {
		a.setError(err)
		return
	}
	leverage, err := strconv.Atoi(strings.TrimSpace(v.leverage))
	if err != nil {
		a.setError(errors.New("leverage must be an integer"))
		return
	}
	order := engine.ContractOrder{ID: rand.Text(), InstrumentID: i.ID, Action: v.action, Side: v.side, Quantity: quantity, Limit: limit, Leverage: leverage}
	side, bound := "Sell", "at or above"
	if buy {
		side, bound = "Buy", "at or below"
	}
	if a.window == nil {
		return
	}
	choice, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: a.window, Type: mygo.MessageQuestion, Title: "Review derivatives Paper order",
		Message: fmt.Sprintf("%s %s × %s %s %s %s", side, quantity, i.NativeID, bound, limit, i.Settle),
		Detail:  fmt.Sprintf("%s %s · %d× leverage. Execution checks a fresh venue quote.", v.action, v.side, leverage),
		Buttons: []string{"Cancel", "Confirm Paper fill"}, DefaultButton: 0, CancelButton: 0})
	if err != nil {
		a.setError(err)
		return
	}
	if choice.Button != 1 {
		return
	}
	a.work("Fetching a fresh two-sided quote for Paper…", func(ctx context.Context) (commit, error) {
		f, err := a.service.Contracts(ctx)
		if err != nil {
			return nil, err
		}
		current, err := f.Instrument(ctx, order.InstrumentID)
		if err != nil {
			return nil, err
		}
		if current.Settle != i.Settle {
			return nil, errors.New("settlement currency changed; reload the instrument")
		}
		q, err := f.ContractQuote(ctx, current)
		if err != nil {
			return nil, err
		}
		account, fill, err := a.service.DB.ContractFill(ctx, current, q, order)
		return func() { a.contracts.quote, a.contracts.account, a.contracts.lastFill = &q, &account, &fill }, err
	})
}

func positiveDecimal(raw string) (decimal.Decimal, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > 48 || strings.ContainsAny(raw, "eE+") {
		return decimal.Zero, errors.New("enter a positive decimal number")
	}
	value, err := decimal.NewFromString(raw)
	if err != nil || value.Sign() <= 0 {
		return decimal.Zero, errors.New("enter a positive decimal number")
	}
	return value, nil
}

func (a *desktop) contractPanel(c *ui.Context, fill bool) {
	v := &a.contracts
	i := v.active
	ui.Text(c, tr(c, "Derivatives markets")).FontSize(20).Bold()
	ui.Row(c).Gap(8).Children(func() {
		ui.Select(c, &v.kind, []string{"perpetual", "future", "option"}).Width(124).Label(tr(c, "Product type")).Disabled(a.busy)
		query := ui.TextInput(c, &v.filter).Width(135).Label(tr(c, "Instrument search")).Disabled(a.busy)
		if query.Submitted() && !a.busy {
			a.findContracts()
		}
		button(c, "Search", true, a.busy, a.findContracts)
	})
	ids := make([]string, len(v.products))
	for j, i := range v.products {
		ids[j] = i.ID
	}
	if len(ids) > 0 {
		ui.Row(c).Gap(8).Children(func() {
			ui.Select(c, &v.selected, ids).Width(280).Label(tr(c, "Native instrument")).Disabled(a.busy)
			button(c, "Load instrument", false, a.busy, a.loadContract)
		})
	}
	if i == nil {
		return
	}
	ui.Text(c, i.NativeID+"  ·  "+i.Venue+"  ·  "+i.Settle+" settlement").FontSize(17).Bold().Wrap()
	if i.Expiry != 0 {
		ui.Text(c, "Expiry  "+time.UnixMilli(i.Expiry).UTC().Format("2006-01-02 15:04 UTC")).TextColor(muted).Wrap()
	}
	if i.Kind == "option" {
		ui.Text(c, strings.ToUpper(i.Right)+"  ·  Strike "+i.Strike.String()+" "+i.Quote).TextColor(muted)
	}
	if v.quote != nil {
		q := v.quote
		ui.Text(c, "Bid  "+q.Bid.String()+"   ·   Ask  "+q.Ask.String()+" "+i.Settle).FontSize(20).Bold().Wrap()
		ui.Text(c, "Venue timestamp  "+time.UnixMilli(q.Timestamp).UTC().Format("15:04:05 UTC")).TextColor(muted)
	} else {
		ui.Text(c, tr(c, "Quote unavailable")).TextColor(amber)
	}
	bars := v.history.Bars
	if len(bars) > 0 {
		chart := ui.Box(c).Background(canvas).MinHeight(240).Clip()
		if fill {
			chart.Grow(1)
		} else {
			chart.Height(330)
		}
		chart.Label(tr(c, "Derivative candlestick chart")).Draw(candleChart(bars[max(0, len(bars)-80):], green, red))
	}
}

func (a *desktop) contractInspector(c *ui.Context) {
	v := &a.contracts
	ui.Text(c, tr(c, "Derivatives Paper")).FontSize(16).Bold()
	i := v.active
	if i == nil {
		ui.Text(c, tr(c, "Select a native instrument")).TextColor(muted)
		return
	}
	if v.account == nil {
		field(c, "Initial balance ("+i.Settle+")", &v.capital, a.busy)
		button(c, "Open isolated account", true, a.busy || v.selected != i.ID, a.openContractAccount)
		return
	}
	account := v.account
	ui.Text(c, "Available  "+account.Available.StringFixed(6)+" "+i.Settle).Wrap()
	ui.Text(c, "Realized P&L  "+account.PnL.StringFixed(6)+" "+i.Settle).Wrap()
	for _, p := range account.Positions {
		if p.Instrument.ID != i.ID {
			continue
		}
		ui.Text(c, fmt.Sprintf("%s %s contracts · %d×", p.Side, p.Quantity, p.Leverage)).Wrap()
	}
	if v.lastFill != nil {
		ui.Text(c, "Filled @ "+v.lastFill.Price.String()+" "+i.Settle).TextColor(cyan)
	}
	disabled := a.busy || v.selected != i.ID
	ui.Select(c, &v.action, []string{"open", "close"}).Label(tr(c, "Position action")).Disabled(disabled)
	ui.Select(c, &v.side, []string{"long", "short"}).Label(tr(c, "Position direction")).Disabled(disabled || i.Kind == "option")
	field(c, "Contracts", &v.qty, disabled)
	ui.Text(c, tr(c, "Price protection (optional)")).TextColor(muted).FontSize(12)
	ui.TextInput(c, &v.limit).Label(tr(c, "Price protection (optional)")).Placeholder(tr(c, "Use quoted price")).Disabled(disabled)
	field(c, "Isolated leverage", &v.leverage, disabled || i.Kind == "option")
	button(c, "Review order", true, disabled || v.quote == nil, a.contractOrder)
	ui.Text(c, tr(c, "Funding is not accrued. Expired positions await official settlement.")).TextColor(muted).Wrap()
}
