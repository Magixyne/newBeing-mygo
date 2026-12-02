package main

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/store"
	mygo "github.com/egoist/mygo"
)

func (a *desktop) togglePlayback() {
	if a.playing {
		a.stopPlayback()
		return
	}
	if a.busy || a.exhausted || a.replay == nil || a.replay.Finished {
		return
	}
	a.playSequence++
	a.playing = true
	a.scheduleStep()
}

func (a *desktop) stopPlayback() {
	a.playSequence++
	a.playing = false
}

func (a *desktop) scheduleStep() {
	delay := time.Second
	switch a.playSpeed {
	case "0.5×":
		delay = 2 * time.Second
	case "2×":
		delay = 500 * time.Millisecond
	case "4×":
		delay = 250 * time.Millisecond
	}
	token := a.playSequence
	time.AfterFunc(delay, func() {
		if a.ctx.Err() != nil {
			return
		}
		mygo.RunOnMain(func() {
			if !a.playing || a.playSequence != token {
				return
			}
			if a.busy {
				a.scheduleStep()
				return
			}
			a.replayCommand(store.ReplayCommand{Action: "step"})
			if a.invalidate != nil {
				a.invalidate()
			}
		})
	})
}

func (a *desktop) replayJournalCommand(action string) store.ReplayCommand {
	tags := strings.FieldsFunc(a.journalTags, func(r rune) bool { return r == ',' })
	return store.ReplayCommand{Action: action, Notes: a.journalNotes, Tags: tags, SaveJournal: true}
}

func (a *desktop) finishReplay() {
	if a.window == nil || a.busy || !a.frozen() {
		return
	}
	a.stopPlayback()
	result, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: a.window, Type: mygo.MessageQuestion,
		Title: "End Replay?", Message: "Ending this session saves your journal and cancels pending Replay orders.",
		Buttons: []string{"Keep session", "End Replay"}, DefaultButton: 0, CancelButton: 0})
	if err != nil {
		a.setError(err)
		return
	}
	if result.Button == 1 {
		a.replayCommand(a.replayJournalCommand("finish"))
	}
}

func (a *desktop) replayTransport(c *ui.Context) {
	ui.Row(c).Padding(8, 16).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, tr(c, "Replay")).Bold().TextColor(amber)
		ui.Text(c, time.UnixMilli(a.replay.Cursor).UTC().Format("Jan 02 15:04 UTC")).TextColor(muted)
		ui.Spacer(c)
		label := "Play"
		if a.playing {
			label = "Pause"
		}
		play := ui.Button(c, tr(c, label)).Tooltip("F7").KeyShortcuts(0, ui.KeyF7).Disabled(a.exhausted || a.busy && !a.playing)
		if !play.IsDisabled() && (play.Clicked() || c.Shortcut(0, ui.KeyF7)) {
			a.togglePlayback()
		}
		step := ui.Button(c, tr(c, "Step one bar")).Tooltip("F8").KeyShortcuts(0, ui.KeyF8).Disabled(a.busy || a.exhausted || a.playing)
		if !step.IsDisabled() && (step.Clicked() || c.Shortcut(0, ui.KeyF8)) {
			a.replayCommand(store.ReplayCommand{Action: "step"})
		}
		ui.Select(c, &a.playSpeed, []string{"0.5×", "1×", "2×", "4×"}).Width(75).Label(tr(c, "Replay speed")).Disabled(a.busy)
		button(c, "End Replay", false, a.busy, a.finishReplay)
	})
}
