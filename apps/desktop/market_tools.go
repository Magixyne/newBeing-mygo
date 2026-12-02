package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/egoist/mygo/ui"
)

type marketTools struct {
	searchOpen         bool
	query, searchVenue string
	found              []string
	results            ui.ListState
	depthMarket        engine.Market
	depth              engine.EventPayload
	trades             []market.TradePrint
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
		feed, ok := a.service.Feed.(interface {
			SearchSpot(context.Context, string, string) ([]string, error)
		})
		if !ok {
			return nil, errors.New("market discovery unavailable")
		}
		if err := a.service.DB.LiveAllowed(ctx); err != nil {
			return nil, err
		}
		results, err := feed.SearchSpot(ctx, venue, query)
		if err == nil {
			err = a.service.DB.LiveAllowed(ctx)
		}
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
		feed, ok := a.service.Feed.(interface {
			SpotDepth(context.Context, engine.Market) (engine.EventPayload, error)
			RecentTrades(context.Context, engine.Market) ([]market.TradePrint, error)
		})
		if !ok {
			return nil, errors.New("market depth unavailable")
		}
		if err := a.service.DB.LiveAllowed(ctx); err != nil {
			return nil, err
		}
		depth, depthErr := feed.SpotDepth(ctx, m)
		stamp := time.Now()
		trades, tradeErr := feed.RecentTrades(ctx, m)
		if err := a.service.DB.LiveAllowed(ctx); err != nil {
			return nil, err
		}
		return func() {
			v := &a.marketTools
			v.depthMarket = m
			v.depth, v.trades, v.bookAt = depth, trades, stamp
			if err := errors.Join(depthErr, tradeErr); err != nil {
				a.setError(err)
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
