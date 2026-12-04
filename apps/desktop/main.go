package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimeclient"
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	flags := flag.NewFlagSet("newbeing", flag.ContinueOnError)
	connect := flags.String("connect", os.Getenv("NEWBEING_RUNTIME_URL"), "connect to an existing loopback runtime URL")
	runtimePath := flags.String("runtime", "", "path to the local newbeing-runtime executable")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if flags.NArg() != 0 || *connect != "" && *runtimePath != "" {
		fmt.Fprintln(os.Stderr, "usage: newbeing [-connect URL | -runtime PATH]")
		os.Exit(2)
	}
	if err := runGUI(*connect, *runtimePath); err != nil {
		fmt.Fprintln(os.Stderr, "newBeing:", err)
		os.Exit(1)
	}
}

func runGUI(connect, runtimePath string) error {
	mygo.App.SetName("newBeing")
	mygo.App.SetLanguages("en", "zh-CN")
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startup, stop := context.WithTimeout(ctx, 12*time.Second)
	defer stop()
	var client *api.Client
	if connect == "" {
		process, err := runtimeclient.Start(startup, runtimePath)
		if err != nil {
			return err
		}
		defer process.Close()
		client = process.Client
	} else {
		var err error
		client, err = api.NewClient(connect, os.Getenv("NEWBEING_RUNTIME_TOKEN"))
		if err != nil {
			return err
		}
		if err := client.Health(startup); err != nil {
			return fmt.Errorf("connect to newBeing runtime: %w", err)
		}
	}
	stop()
	app := newDesktop(ctx, client)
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
			if app.tab == research && app.alpha.mode == alphaResearchMode {
				app.importAlphaPath(ev.Paths[0])
				app.feedback(app.status, nil)
				return
			}
			app.tab = arbitrage
			app.importPath(ev.Paths[0])
			app.feedback(app.status, nil)
		})
		app.restore()
		app.pollRuntime()
	})
	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		if app.window != nil {
			app.window.Restore()
			app.window.Focus()
		}
	})
	mygo.App.OnQuit(func() {
		if app.cancelWork != nil {
			app.cancelWork()
		}
		save, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_, _ = api.SavePreferences.Call(save, client, app.prefs)
	})
	mygo.App.OnWindowAllClosed(func() { mygo.App.Quit() })
	return mygo.App.Run()
}
