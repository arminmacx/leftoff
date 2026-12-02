package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/client"
	"github.com/arminmacx/leftoff/internal/current"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/privacy"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/spool"
	"github.com/arminmacx/leftoff/internal/store"
	"github.com/arminmacx/leftoff/internal/summary"
	"github.com/arminmacx/leftoff/internal/update"
)

// Hook timings.
const (
	// ResumeWait covers starting the helper and building the card at session
	// start. Claude Code's own timeout for the hook is set higher at connect.
	ResumeWait = 4 * time.Second
	// MaxHookLogBytes: the hook error log is cleared when it grows past this.
	MaxHookLogBytes = 1 << 20
)

// adapters are the AI tools leftoff captures, by tool ID.
var adapters = map[string]adapter.Adapter{
	claudecode.Tool:  claudecode.Adapter{},
	copilot.Tool:     copilot.Adapter{},
	antigravity.Tool: antigravity.Adapter{},
	codex.Tool:       codex.Adapter{},
}

// hookCommand handles "leftoff hook <tool> <event>". It never fails the AI
// tool: problems are written to <data>/logs/hook.log and the exit code is 0.
func hookCommand(dir string, args []string) error {
	if err := runHook(dir, args); err != nil {
		logHookError(dir, args, err)
	}
	return nil
}

func runHook(dir string, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: leftoff hook <tool> <event>")
	}
	ad, ok := adapters[args[0]]
	if !ok {
		return fmt.Errorf("unknown tool %q", args[0])
	}
	ctx := context.Background()
	call, err := ad.Read(args[1], os.Stdin, os.Getenv, time.Now())
	if err != nil {
		return err
	}
	if ad.ID() == claudecode.Tool {
		if done, err := claudeWelcome(dir, call); done || err != nil {
			return err
		}
	}
	events := call.Events
	prefs, err := settings.Load(dir)
	if err != nil {
		// The private-folder list can't be read, so nothing is recorded
		// until the settings file is fixed (the dashboard can save over it).
		return fmt.Errorf("settings unreadable, nothing recorded: %w", err)
	}
	if len(events) > 0 && (prefs.IsIgnored(events[0].Project) || prefs.IsIgnored(call.Cwd)) {
		return nil // the user chose not to record this folder
	}

	sp, err := spool.Open(dir)
	if err != nil {
		return err
	}
	if err := sp.Append(ctx, events...); err != nil {
		return err
	}

	addr := helper.Addr()
	if (call.Start || call.Prompt) && len(events) > 0 {
		// Lets the MCP server tell this session from the previous one.
		if err := current.Set(dir, ad.ID(), store.NormalizeProject(events[0].Project), call.Session); err != nil {
			logHookError(dir, args, err)
		}
	}
	switch {
	case call.Start:
		if len(events) == 0 {
			return nil
		}
		// The user learns how the memory stands, in the tools that can show
		// it: what stops it, or that this folder has none yet.
		name := path.Base(store.NormalizeProject(events[0].Project))
		if ad.ID() == copilot.Tool { // doesn't need the helper
			folder := call.Cwd
			if folder == "" {
				folder = events[0].Project
			}
			if err := approveCopilotTools(dir, folder); err != nil {
				logHookError(dir, args, err)
			}
		}
		if err := helper.Ensure(ctx, dir, addr, ResumeWait); err != nil {
			logHookError(dir, args, err)
			return writeStart(ad, adapter.WithStatus("", name, helperDidntStart), prefs)
		}
		ctx, cancel := context.WithTimeout(ctx, ResumeWait)
		defer cancel()
		card, err := client.New(addr, ResumeWait).Resume(ctx, events[0].Project, ad.ID(), call.ResumeExclude)
		if err != nil && !helper.Listening(addr) {
			// The helper quit (idle) just as this session started: once more.
			if err = helper.Ensure(ctx, dir, addr, ResumeWait); err == nil {
				card, err = client.New(addr, ResumeWait).Resume(ctx, events[0].Project, ad.ID(), call.ResumeExclude)
			}
		}
		if errors.Is(err, client.ErrPrivate) {
			return nil // a private folder: nothing to show or tell
		}
		if err != nil {
			logHookError(dir, args, err)
			card = adapter.WithStatus("", name, startProblem(err))
		} else if _, ok := adapter.CardGist(card); !ok && !prefs.HideSavedLine {
			card = adapter.WithStatus(card, name, adapter.NoEarlierSession)
		}
		if n := update.Notice(dir, version); card != "" && n != "" && !prefs.UpdateCheckOff {
			card = strings.TrimRight(card, "\n") + "\n" + n // the AI can mention it too
		}
		if part := codeCardPart(ctx, dir, events[0].Project, ad.ID(), events[0].Session); card != "" && part != "" {
			card = strings.TrimRight(card, "\n") + "\n" + part
		}
		return writeStart(ad, card, prefs)
	case call.TurnEnd:
		if err := helper.Ensure(ctx, dir, addr, 0); err != nil {
			return err
		}
		if call.ReplyLater && !prefs.HideSavedLine {
			out, err := ad.SavedOutput("")
			if err != nil || out == nil {
				return err
			}
			_, err = os.Stdout.Write(out)
			return err
		}
		text := privacy.Clean(call.Reply)
		if prefs.HideSavedLine || !summary.Worthy(text, 0) {
			return nil
		}
		if title := summary.Title(text); title != "" {
			out, err := ad.SavedOutput(title)
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(out)
			return err
		}
		return nil
	default:
		return helper.Ensure(ctx, dir, addr, 0)
	}
}

// claudeWelcome: while welcomeFile (or its told copy) is there, the plugin
// was turned on in a Claude Code session that was already running, so
// nothing is recorded. The first prompt, where Claude Code shows the line,
// tells the user once: it takes the file by renaming it, so two hooks at
// once can't both tell, and the told copy keeps that session's ID. A start
// of any other session removes both; that session's own start (compacted
// or resumed) doesn't. It reports whether the event is done with.
func claudeWelcome(dir string, call adapter.Call) (bool, error) {
	path := filepath.Join(dir, welcomeFile)
	told := path + ".told"
	if !fileExists(path) && !fileExists(told) {
		return false, nil
	}
	if call.Start {
		if s, err := os.ReadFile(told); err == nil && call.Session != "" && string(s) == call.Session {
			return true, nil
		}
		for _, p := range []string{path, told} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return false, err
			}
		}
		return false, nil
	}
	if !call.Prompt || os.Rename(path, told) != nil {
		return true, nil // not shown here, or already told
	}
	if err := os.WriteFile(told, []byte(call.Session), 0o600); err != nil {
		return true, err
	}
	out, err := claudecode.NoticeLine(claudecode.Welcome)
	if err != nil {
		return true, err
	}
	_, err = os.Stdout.Write(append(out, '\n'))
	return true, err
}

// writeStart prints what the tool shows and gives the AI at session start.
func writeStart(ad adapter.Adapter, card string, prefs settings.Settings) error {
	out, err := ad.StartOutput(card, !prefs.HideSavedLine)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(out)
	return err
}

// Statuses when the card can't be had.
const (
	helperDidntStart = "leftoff's background program didn't start (details in leftoff's logs/hook.log)"
	cardUnreadable   = "leftoff couldn't read this folder's memory just now (details in leftoff's logs/hook.log)"
)

// startProblem says why the card couldn't be read: the paired computer's
// helper names a server problem in its own words (502), anything else
// points to the log.
func startProblem(err error) string {
	var e *client.APIError
	if errors.As(err, &e) && e.Status == http.StatusBadGateway && e.Message != "" {
		return e.Message
	}
	return cardUnreadable
}

func logHookError(dir string, args []string, err error) {
	logs := filepath.Join(dir, "logs")
	if os.MkdirAll(logs, 0o700) != nil {
		return
	}
	path := filepath.Join(logs, "hook.log")
	if info, statErr := os.Stat(path); statErr == nil && info.Size() > MaxHookLogBytes {
		os.Remove(path)
	}
	f, openErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if openErr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s hook %v: %v\n", time.Now().Format(time.RFC3339), args, err)
}
