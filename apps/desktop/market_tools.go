package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/egoist/mygo/ui"
)

type marketTools struct {
	searchOpen         bool
	query, searchVenue string
	found              []string
	results            ui.ListState
	depthMarket        engine.Market
	depth              engine.EventPayload
	trades             []model.TradePrint
	bookAt             time.Time
}

func (a *desktop) marketSearch(c *ui.Context) {
	v := &a.marketTools
	b := ui.Button(c, tr(c, "Find market")).Tooltip("Search active products on the selected venue")
	if b.Clicked() {
		v.searchOpen = !v.searchOpen
	}
	ui.Popover(c, b, &v.searchOpen, func() {
		ui.Column(c).Width(280).Padding(10).Gap(7).Children(func() {
			text := ui.TextInput(c, &v.query).Label(tr(c, "Market search")).Placeholder("Base, quote or pair").Disabled(a.busy)
			if text.Submitted() {
				a.searchMarket()
			}
			button(c, "Search "+a.exchange, true, a.busy, a.searchMarket)
			if a.exchange != v.searchVenue {
				return
			}
			if len(v.found) == 0 {
				ui.Text(c, tr(c, "No matching active products")).TextColor(muted)
				return
			}
			ui.List(c, &v.results, len(v.found), func(i int) {
				pair := v.found[i]
				button(c, pair, false, a.busy, func() {
					a.pair = pair
					v.searchOpen = false
					if a.tab == markets {
						a.loadMarket()
					}
				})
			}).Label(tr(c, "Active trading pairs")).Height(240)
		})
	})
}

func (a *desktop) searchMarket() {
	venue, query := a.exchange, a.marketTools.query
	a.work("Searching "+venue+" products…", func(ctx context.Context) (commit, error) {
		results, err := api.SearchMarket.Call(ctx, a.runtime, api.MarketSearch{Exchange: venue, Query: query})
		return func() {
			a.marketTools.searchVenue, a.marketTools.found = venue, results
			a.marketTools.results = ui.ListState{}
		}, err
	})
}

func (a *desktop) loadDepth() {
	m := a.market
	if m != a.selection() {
		a.setError(errors.New("load the selected market before reading its depth"))
		return
	}
	a.work("Reading public order book and trades…", func(ctx context.Context) (commit, error) {
		view, err := api.Depth.Call(ctx, a.runtime, m)
		if err != nil {
			return nil, err
		}
		return func() {
			v := &a.marketTools
			v.depthMarket = m
			v.depth, v.trades, v.bookAt = view.Book, view.Trades, view.ReceivedAt
			if len(view.Warnings) != 0 {
				a.setError(errors.New(strings.Join(view.Warnings, " · ")))
			}
		}, nil
	})
}

func (a *desktop) depthPanel(c *ui.Context) {
	v := &a.marketTools
	ui.Text(c, tr(c, "Public order book")).Bold().Role(ui.RoleHeading)
	button(c, "Refresh depth and trades", false, a.busy || a.selection() != a.market, a.loadDepth)
	if v.depthMarket != a.market || v.depthMarket != a.selection() {
		ui.Text(c, tr(c, "Load depth for the selected pair.")).TextColor(muted)
		return
	}
	if !v.bookAt.IsZero() {
		stamp := v.bookAt.UTC().Format("15:04:05 UTC")
		if time.Since(v.bookAt) > 15*time.Second {
			stamp += " · retained snapshot"
		}
		ui.Text(c, stamp).TextColor(muted)
	}
	up, down := a.directionColors()
	if len(v.depth.Asks) == 0 || len(v.depth.Bids) == 0 {
		ui.Text(c, tr(c, "Book unavailable")).TextColor(amber)
	}
	for _, side := range []struct {
		name   string
		levels []engine.BookLevel
		color  ui.Color
	}{{"Ask", v.depth.Asks, down}, {"Bid", v.depth.Bids, up}} {
		for i, l := range side.levels[:min(8, len(side.levels))] {
			j := i
			label := side.name
			if j > 0 {
				label = ""
			}
			ui.Row(c).Gap(5).Children(func() {
				ui.Text(c, label).Width(24).TextColor(muted)
				ui.Text(c, l.Price.String()).TextColor(side.color).Width(102)
				ui.Text(c, l.Quantity.String()).TextColor(ink).Wrap()
			})
		}
	}
	ui.Box(c).Height(1).Background(border)
	ui.Text(c, tr(c, "Public trade prints")).Bold().Role(ui.RoleHeading)
	if len(v.trades) == 0 {
		ui.Text(c, tr(c, "Trade prints unavailable")).TextColor(muted)
	}
	for _, t := range v.trades {
		color := muted
		switch t.Side {
		case "buy":
			color = up
		case "sell":
			color = down
		}
		ui.Text(c, fmt.Sprintf("%s  %s %s @ %s", time.UnixMilli(t.At).UTC().Format("15:04:05"), strings.ToUpper(t.Side), t.Quantity, t.Price)).TextColor(color).Wrap()
	}
}
