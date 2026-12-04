package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type watchView struct {
	show            bool
	exchange        string
	pairs           []string
	selected, draft string
	list            ui.ListState
}

func (a *desktop) watchEdit(action string) {
	v := a.watch
	pair := v.selected
	if action == "add" {
		pair = strings.ToUpper(strings.TrimSpace(v.draft))
		if !strings.Contains(pair, "/") && pair != "" {
			quote := "USDT"
			if a.market.Exchange == "kraken" || a.market.Exchange == "coinbaseexchange" {
				quote = "USD"
			}
			pair += "/" + quote
		}
	}
	if pair == "" || a.market.Exchange == "" {
		a.setError(errors.New("choose a market pair first"))
		return
	}
	exchange := a.market.Exchange
	a.work("Saving watchlist…", func(ctx context.Context) (commit, error) {
		pairs, err := api.EditWatchlist.Call(ctx, a.runtime, api.WatchlistEdit{Exchange: exchange, Symbol: pair, Action: action})
		return func() {
			a.watch.pairs = pairs
			if action == "add" {
				a.watch.draft = ""
				a.watch.selected = pair
			}
			if !slices.Contains(pairs, a.watch.selected) {
				a.watch.selected = ""
			}
		}, err
	})
}

func (a *desktop) watchOpen(pair string) {
	if a.busy || a.frozen() {
		return
	}
	a.exchange, a.pair = a.watch.exchange, pair
	a.watch.selected = pair
	a.loadMarket()
}

func (a *desktop) watchExport() {
	if a.window == nil || a.busy || a.frozen() {
		return
	}
	body, err := model.ExportWatchlist(a.watch.exchange, a.watch.pairs)
	if err != nil {
		a.setError(err)
		return
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: a.window, Title: "Export watchlist for OpenMarket",
		DefaultPath: "newbeing-" + a.watch.exchange + ".txt", Filters: []mygo.FileFilter{{Name: "Watchlist text", Extensions: []string{"txt"}}}})
	if err != nil {
		a.setError(err)
		return
	}
	if path == "" {
		return
	}
	if filepath.Ext(path) == "" {
		path += ".txt"
	}
	a.work("Saving watchlist export…", func(ctx context.Context) (commit, error) {
		err := os.WriteFile(path, []byte(body), 0600)
		return func() { a.status = "Saved " + filepath.Base(path) }, err
	})
}

func (a *desktop) watchPanel(c *ui.Context, dense bool) {
	v := &a.watch
	ui.Column(c).Fill().Padding(10).Gap(8).Background(panel).Children(func() {
		ui.Row(c).Gap(5).Children(func() {
			ui.Text(c, tr(c, "Watchlist")).Bold().FontSize(15)
			ui.Spacer(c)
			b := ui.Button(c, tr(c, "Hide")).Tooltip("Hide watchlist")
			if b.Clicked() {
				v.show = false
			}
		})
		if v.exchange == "" {
			ui.Text(c, tr(c, "Load a market to open its watchlist")).TextColor(muted).Wrap()
			return
		}
		ui.Text(c, v.exchange).FontSize(11).TextColor(muted)
		if len(v.pairs) == 0 {
			ui.Text(c, tr(c, "Add a pair below")).TextColor(muted)
		}
		list := ui.List(c, &v.list, len(v.pairs), func(i int) {
			pair := v.pairs[i]
			b := ui.Button(c, pair).Selected(pair == v.selected).Tooltip("Open " + pair).Disabled(a.busy)
			if pair == v.selected {
				b.Background(cyan).TextColor(canvas).Bold()
			}
			if b.Clicked() {
				a.watchOpen(pair)
			}
		}).Label(tr(c, "Saved market pairs")).MinHeight(100)
		if dense {
			list.Grow(1)
		} else {
			list.Height(132)
		}
		input := ui.TextInput(c, &v.draft).Label(tr(c, "Market pair to add")).Placeholder("e.g. ETH/USDT").Disabled(a.busy)
		if input.Submitted() {
			a.watchEdit("add")
		}
		button(c, "Add pair", false, a.busy || strings.TrimSpace(v.draft) == "", func() { a.watchEdit("add") })
		ui.Row(c).Gap(4).Children(func() {
			button(c, "↑", false, a.busy || v.selected == "", func() { a.watchEdit("up") })
			button(c, "↓", false, a.busy || v.selected == "", func() { a.watchEdit("down") })
			button(c, "Remove", false, a.busy || v.selected == "", func() { a.watchEdit("remove") })
		})
		ui.Row(c).Gap(4).Children(func() {
			b := ui.Button(c, tr(c, "Copy")).Disabled(len(v.pairs) == 0 || a.busy).Tooltip("Copy TradingView-format symbols")
			if b.Clicked() {
				data, err := model.ExportWatchlist(v.exchange, v.pairs)
				if err != nil {
					a.setError(err)
				} else {
					c.WriteClipboardThen(data, func(err error) { a.feedback("Watchlist copied", err) })
				}
			}
			button(c, "Export…", false, a.busy || len(v.pairs) == 0, a.watchExport)
		})
	})
}

func (a *desktop) acceptWatchlist(exchange string, pairs []string) {
	if a.watch.exchange != exchange {
		a.watch.list = ui.ListState{}
	}
	a.watch.exchange, a.watch.pairs = exchange, pairs
	if slices.Contains(pairs, a.market.Symbol) {
		a.watch.selected = a.market.Symbol
	} else {
		a.watch.selected = ""
	}
}
