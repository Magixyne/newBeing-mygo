package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/SwufeFox/newBeing/desktop/internal/mcp"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "mcp":
	default:
		fmt.Fprintln(os.Stderr, "usage: newbeing [mcp]")
		os.Exit(2)
	}
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "newBeing:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	dir := os.Getenv("NEWBEING_DATA_DIR")
	if dir == "" {
		var err error
		dir, err = os.UserConfigDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(dir, "newBeing")
	}
	db, err := store.Open(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service := workstation.Service{DB: db, Feed: market.New()}
	if len(args) == 1 {
		return mcp.Serve(ctx, service)
	}
	app := newDesktop(ctx, service)
	mygo.App.SetName("newBeing")
	mygo.App.SetLanguages("en", "zh-CN")
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	mygo.App.OnReady(func() {
		app.window = mygo.NewWindow(mygo.WindowOptions{
			Title: "newBeing", Width: 1280, Height: 820, MinWidth: 720, MinHeight: 580,
			Content: ui.View(app.view), StateKey: "workstation",
		})
		app.window.SetMenu(app.menu())
		app.window.OnFileDrop(func(ev *mygo.FileDropEvent) {
			if app.frozen() || app.busy || len(ev.Paths) != 1 || !strings.EqualFold(filepath.Ext(ev.Paths[0]), ".json") {
				return
			}
			app.tab = arbitrage
			app.importPath(ev.Paths[0])
			app.feedback(app.status, nil)
		})
		app.restore()
		app.pollNavigation()
	})
	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		if app.window != nil {
			app.window.Restore()
			app.window.Focus()
		}
	})
	mygo.App.OnQuit(func() { _ = db.SavePreferences(context.Background(), app.prefs) })
	mygo.App.OnWindowAllClosed(func() { mygo.App.Quit() })
	return mygo.App.Run()
}
