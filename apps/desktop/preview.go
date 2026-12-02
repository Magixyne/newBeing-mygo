package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/egoist/mygo/ui"
)

func (a *desktop) removePreview(id string) {
	a.previews = slices.DeleteFunc(a.previews, func(item store.PaperPreview) bool { return item.ID == id })
	if a.ticketPreview != nil && a.ticketPreview.ID == id {
		a.ticketPreview = nil
	}
}

func (a *desktop) discardPreview(id string) {
	a.work("Discarding order review…", func(ctx context.Context) (commit, error) {
		err := a.service.DB.DismissPreview(ctx, id)
		return func() { a.removePreview(id) }, err
	})
}

func (a *desktop) executePreview(preview store.PaperPreview) {
	if a.frozen() || a.busy {
		return
	}
	a.work("Checking price and available balance…", func(ctx context.Context) (commit, error) {
		q, err := a.service.Feed.Quote(ctx, preview.Market)
		if err != nil {
			return nil, err
		}
		p, account, err := a.service.DB.ConfirmPreview(ctx, preview.ID, q)
		if errors.Is(err, store.ErrPriceMoved) {
			return nil, errors.New("the price moved beyond your protection. Discard this review to request a new quote")
		}
		return func() {
			a.removePreview(p.ID)
			_, quote, _ := strings.Cut(a.market.Symbol, "/")
			if account.Exchange == a.market.Exchange && account.Quote == quote {
				a.shared.account = &account
			}
			for i, acc := range a.accounts.Spot {
				if acc.ID == account.ID {
					a.accounts.Spot[i] = account
					break
				}
			}
			a.status = fmt.Sprintf("Paper fill · %s %s at %s", p.Quantity, p.Market.Symbol, p.Fill.Price)
		}, err
	})
}

func (a *desktop) previewCard(c *ui.Context, p store.PaperPreview) {
	_, quote, _ := strings.Cut(p.Market.Symbol, "/")
	protection := "Highest buy price"
	if p.Side == "sell" {
		protection = "Lowest sell price"
	}
	ui.Column(c).Background(canvas).Padding(10).Gap(6).Children(func() {
		ui.Text(c, fmt.Sprintf("%s %s %s", tr(c, p.Side), p.Quantity, p.Market.Symbol)).Bold().Wrap()
		ui.Text(c, fmt.Sprintf("%s · %s %s · %s %s", p.Market.Exchange, tr(c, "Quote"), p.Price, tr(c, "Fee"), p.Fee)).TextColor(muted).Wrap()
		ui.Text(c, fmt.Sprintf("%s  %s %s", tr(c, protection), p.Protection, quote)).Wrap()
		expired := time.Now().UnixMilli() >= p.Expires
		if expired {
			ui.Text(c, tr(c, "Quote review expired")).Wrap().TextColor(amber)
		}
		ui.Row(c).Gap(6).Children(func() {
			button(c, "Confirm Paper fill", true, a.busy || expired, func() { a.executePreview(p) })
			button(c, "Discard", false, a.busy, func() { a.discardPreview(p.ID) })
		})
	})
}
