package main

import (
	"context"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var workspaces = []string{markets, research, replayView, derivatives, arbitrage}

func (a *desktop) frozen() bool { return a.replay != nil && !a.replay.Finished }

func (a *desktop) feedback(message string, err error) {
	if err != nil {
		a.setError(err)
	} else {
		a.status, a.statusError = message, false
	}
	if a.invalidate != nil {
		a.invalidate()
	}
}

func (a *desktop) announceStatus(c *ui.Context) {
	if a.status == a.announced {
		return
	}
	a.announced = a.status
	if a.status != "" {
		c.Announce(a.status)
	}
}

func (a *desktop) directionColors() (ui.Color, ui.Color) {
	if a.prefs.Contrast {
		return ui.RGB(96, 165, 250), ui.RGB(251, 146, 60)
	}
	return green, red
}

func (a *desktop) settings(c *ui.Context) {
	b := ui.Button(c, tr(c, "Settings")).Tooltip("Workspace accessibility and layout")
	if b.Clicked() {
		a.settingsOpen = !a.settingsOpen
	}
	ui.Popover(c, b, &a.settingsOpen, func() {
		ui.Column(c).Width(270).Padding(12).Gap(8).Children(func() {
			ui.Text(c, tr(c, "Workspace settings")).Role(ui.RoleHeading).Bold()
			current := a.prefs.Language
			if current == "" {
				current = c.Locale()
			}
			selected := "English"
			if strings.HasPrefix(current, "zh") {
				selected = "简体中文"
			}
			before := selected
			ui.Select(c, &selected, []string{"English", "简体中文"}).Label(tr(c, "Language"))
			if before != selected {
				a.prefs.Language = "en"
				if selected == "简体中文" {
					a.prefs.Language = "zh-CN"
				}
				mygo.App.SetLocale(a.prefs.Language)
			}

			ui.Checkbox(c, &a.prefs.Contrast, tr(c, "Blue / orange direction colors"))
			button(c, "Reset pane sizes", false, false, func() { a.prefs.Inspector, a.prefs.Watchlist = 310, 188 })
			button(c, "Save settings", true, a.busy, func() {
				p := a.prefs
				a.work("Saving preferences…", func(ctx context.Context) (commit, error) {
					_, err := api.SavePreferences.Call(ctx, a.runtime, p)
					return func() { a.settingsOpen = false }, err
				})
			})
		})
	})
}

func (a *desktop) toolbar(c *ui.Context, width float32) {
	frozen := a.frozen()
	ui.Row(c).Padding(10, 16).Gap(8).Background(panel).Children(func() {
		ui.Text(c, tr(c, "newBeing")).FontSize(22).Bold().TextColor(ink).Width(118).Role(ui.RoleHeading)
		if width >= 1120 {
			for _, tab := range workspaces {
				b := ui.Button(c, tr(c, tab)).Selected(a.tab == tab).Disabled(a.busy || frozen && tab != replayView)
				if a.tab == tab {
					b.Background(cyan).TextColor(canvas).Bold()
				}
				if b.Clicked() && !b.IsDisabled() {
					a.changeTab(tab)
				}
			}
		} else {
			current := tr(c, a.tab)
			choice := current
			labels := make([]string, len(workspaces))
			for i, tab := range workspaces {
				labels[i] = tr(c, tab)
			}
			ui.Select(c, &choice, labels).Label(tr(c, "Workspace")).Width(145).Disabled(a.busy || frozen)
			if choice != current {
				for i, label := range labels {
					if label == choice {
						a.changeTab(workspaces[i])
						break
					}
				}
			}
		}
		ui.Spacer(c)
		if !frozen && width >= 690 {
			b := ui.Button(c, tr(c, "Accounts")).Tooltip("Review simulated orders and balances").Disabled(a.busy)
			if b.Clicked() {
				a.accountsOpen = !a.accountsOpen
				if a.accountsOpen {
					a.loadAccounts()
				}
			}
			ui.Popover(c, b, &a.accountsOpen, func() {
				ui.Scroll(c).Width(330).MaxHeight(505).Children(func() {
					ui.Column(c).Padding(12).Gap(8).Children(func() { a.renderAccounts(c) })
				})
			})
		}
		if !frozen && a.tab == markets && width >= 960 {
			w := ui.Button(c, tr(c, "Watchlist")).Selected(a.watch.show).Tooltip("Show or hide saved market pairs")
			if w.Clicked() {
				a.watch.show = !a.watch.show
			}
		}
		{
			button := ui.Button(c, tr(c, "Context")).Tooltip("Open local AI Context")
			if button.Clicked() {
				a.aiOpen = !a.aiOpen
				if a.aiOpen {
					a.loadContextSample()
				}
			}
			ui.Popover(c, button, &a.aiOpen, func() {
				ui.Scroll(c).Width(310).MaxHeight(475).Children(func() {
					ui.Column(c).Padding(12).Gap(8).Children(func() { a.renderAI(c) })
				})
			})
		}
		a.settings(c)
		ui.Text(c, tr(c, "PAPER")).FontSize(12).Bold().TextColor(amber)
	})
}

func (a *desktop) workspaceLayout(c *ui.Context, width float32) {
	if width < 960 {
		tabs := []string{"Overview", "Controls"}
		if a.tab == markets {
			tabs = append(tabs, "Watchlist")
		}
		if a.tab == research {
			tabs[1] = "Backtest setup"
			if a.alpha.mode == alphaResearchMode {
				tabs[1] = "AlphaLab setup"
			}
		}
		for i := range tabs {
			tabs[i] = tr(c, tabs[i])
		}
		a.compactPane = min(a.compactPane, len(tabs)-1)
		ui.Column(c).Grow(1).MinHeight(0).Padding(8, 12, 12).Gap(8).Children(func() {
			ui.Tabs(c, &a.compactPane, tabs...).Label(tr(c, "Workspace panels"))
			ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).AlignItems(ui.Stretch).Children(func() {
					switch a.compactPane {
					case 1:
						a.inspector(c)
					case 2:
						a.watchPanel(c, false)
					default:
						a.mainPanel(c, false)
					}
				})
			})
		})
		return
	}
	ui.Column(c).Grow(1).MinHeight(0).Padding(10, 12, 12).Children(func() {
		main := func() {
			ui.Split(c, &a.prefs.Inspector, func() {
				ui.Column(c).Fill().Children(func() { a.mainPanel(c, true) })
			}, func() {
				ui.Scroll(c).Fill().Children(func() { a.inspector(c) })
			}).Fill().SplitSecond().SplitGap(10).SplitReset(310).SplitLimits(ui.SplitLimits{FirstMin: 330, SecondMin: 250, SecondMax: 490}).Label(tr(c, "Resize inspector"))
		}
		if a.tab == markets && a.watch.show && !a.frozen() {
			ui.Split(c, &a.prefs.Watchlist, func() { a.watchPanel(c, true) }, main).
				Fill().SplitGap(10).SplitReset(188).SplitLimits(ui.SplitLimits{FirstMin: 146, FirstMax: 270, SecondMin: 585}).Label(tr(c, "Resize watchlist"))
		} else {
			main()
		}
	})
}

func (a *desktop) menu() *mygo.Menu {
	view := []*mygo.MenuItem{}
	for i, tab := range workspaces {
		view = append(view, &mygo.MenuItem{Label: tab, Accelerator: "CmdOrCtrl+" + string(rune('1'+i)), Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
			a.changeTab(tab)
			a.feedback(a.status, nil)
		}})
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: "File", Submenu: []*mygo.MenuItem{
			{Label: "Import recorded events…", Accelerator: "CmdOrCtrl+Shift+I", Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if a.frozen() || a.busy {
					return
				}
				a.tab = arbitrage
				a.importEvidenceFile()
				a.feedback(a.status, nil)
			}},
			{Label: "Export watchlist…", Click: func(_ *mygo.MenuItem, _ *mygo.Window) { a.watchExport() }},
			mygo.Separator(), {Role: mygo.RoleClose},
		}},
		{Role: mygo.RoleEditMenu},
		{Label: "Workspace", Submenu: view},
	})
}

func (a *desktop) pollRuntime() {
	if a.ctx.Err() != nil {
		return
	}
	time.AfterFunc(1200*time.Millisecond, func() {
		ctx, stop := context.WithTimeout(a.ctx, 700*time.Millisecond)
		defer stop()
		activity, err := api.Activity.Call(ctx, a.runtime, api.Empty{})
		if err == nil {
			mygo.RunOnMain(func() {
				if a.busy || a.ctx.Err() != nil {
					return
				}
				if a.replayChanged(activity) {
					a.work("Syncing Replay…", func(ctx context.Context) (commit, error) {
						view, err := api.Workspace.Call(ctx, a.runtime, api.Empty{})
						return func() { a.syncReplay(view.Replay) }, err
					})
					a.feedback(a.status, nil)
					return
				}
				n := activity.Navigation
				if n.ID == "" || n.ID == a.navigationSeen || a.frozen() {
					return
				}
				a.navigationSeen = n.ID
				a.applyNavigation(n)
			})
		}
		a.pollRuntime()
	})
}

func (a *desktop) replayChanged(activity model.WorkspaceActivity) bool {
	if activity.ReplayID == "" {
		return a.frozen()
	}
	return !a.frozen() || a.replay.ID != activity.ReplayID || a.replay.Revision != activity.ReplayRevision
}

func (a *desktop) applyNavigation(n model.Navigation) {
	if a.frozen() {
		return
	}
	tabs := map[string]string{"markets": markets, "research": research, "replay": replayView, "derivatives": derivatives, "arbitrage": arbitrage}
	tab := tabs[n.Workspace]
	if n.ResultID == "" {
		a.changeTab(tab)
		a.feedback(a.status, nil)
		return
	}
	if tab != research {
		return
	}
	a.work("Opening saved research…", func(ctx context.Context) (commit, error) {
		r, err := api.BacktestResult.Call(ctx, a.runtime, api.ID{ID: n.ResultID})
		if err != nil {
			return nil, err
		}
		items, err := api.Backtests.Call(ctx, a.runtime, api.Empty{})
		return func() {
			a.tab, a.results, a.compactPane = research, items, 0
			a.alpha.mode = 0
			a.selectResult(r)
		}, err
	})
}
