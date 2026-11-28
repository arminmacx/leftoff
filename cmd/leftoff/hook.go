package main

import (
	"context"
	"fmt"
	"os"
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
	if call.Session != "" {
		if err := noteTurn(dir, ad.ID(), call.Session, events); err != nil {
			logHookError(dir, args, err)
		}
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
		if err := helper.Ensure(ctx, dir, addr, ResumeWait); err != nil {
			return err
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
		if err != nil {
			return err
		}
		if n := update.Notice(dir, version); card != "" && n != "" && !prefs.UpdateCheckOff {
			card = strings.TrimRight(card, "\n") + "\n" + n // the AI can mention it too
		}
		out, err := ad.StartOutput(card, !prefs.HideSavedLine)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err
	case call.TurnEnd:
		if err := helper.Ensure(ctx, dir, addr, 0); err != nil {
			return err
		}
		chat := isSmallTalk(dir, ad.ID(), call.Session)
		if chat {
			endSmallTalk(dir, ad.ID(), call.Session) // the turn is over
		}
		if call.ReplyLater && !prefs.HideSavedLine && !chat {
			out, err := ad.SavedOutput("")
			if err != nil || out == nil {
				return err
			}
			_, err = os.Stdout.Write(out)
			return err
		}
		text := privacy.Clean(call.Reply)
		if prefs.HideSavedLine || !summary.Worthy(text, 0) || (chat && summary.SmallTalkReply(text)) {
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
