package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff-mem/internal/client"
	"github.com/arminmacx/leftoff-mem/internal/current"
	"github.com/arminmacx/leftoff-mem/internal/helper"
	"github.com/arminmacx/leftoff-mem/internal/privacy"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/spool"
	"github.com/arminmacx/leftoff-mem/internal/store"
	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Hook timings.
const (
	// ResumeWait covers starting the helper and building the card at session
	// start. Claude Code's own timeout for the hook is set higher at connect.
	ResumeWait = 4 * time.Second
	// MaxHookLogBytes: the hook error log is cleared when it grows past this.
	MaxHookLogBytes = 1 << 20
)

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
	if args[0] != claudecode.Tool {
		return fmt.Errorf("unknown tool %q", args[0])
	}
	ctx := context.Background()
	in, err := claudecode.ReadInput(os.Stdin)
	if err != nil {
		return err
	}
	in.HookEventName = args[1] // trust our own registration over the payload
	events := in.Events(os.Getenv("CLAUDE_PROJECT_DIR"), time.Now())
	prefs, err := settings.Load(dir)
	if err != nil {
		// The private-folder list can't be read, so nothing is recorded
		// until the settings file is fixed (the dashboard can save over it).
		return fmt.Errorf("settings unreadable, nothing recorded: %w", err)
	}
	if len(events) > 0 && (prefs.IsIgnored(events[0].Project) || prefs.IsIgnored(in.Cwd)) {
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
	switch args[1] {
	case "SessionStart", "UserPromptSubmit":
		if len(events) > 0 {
			// Lets the MCP server tell this session from the previous one.
			if err := current.Set(dir, claudecode.Tool, store.NormalizeProject(events[0].Project), in.SessionID); err != nil {
				logHookError(dir, args, err)
			}
		}
	}
	switch args[1] {
	case "SessionStart":
		if len(events) == 0 {
			return nil
		}
		if err := helper.Ensure(ctx, dir, addr, ResumeWait); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, ResumeWait)
		defer cancel()
		card, err := client.New(addr, ResumeWait).Resume(ctx, events[0].Project, claudecode.Tool, in.ResumeExclude())
		if err != nil {
			return err
		}
		// Plain stdout of a SessionStart hook goes into the model's context.
		fmt.Print(card)
		return nil
	case "Stop":
		if err := helper.Ensure(ctx, dir, addr, 0); err != nil {
			return err
		}
		text := privacy.Clean(in.LastAssistantMessage)
		if prefs.HideSavedLine || !summary.Worthy(text, 0) {
			return nil
		}
		if title := summary.Title(text); title != "" {
			line, err := claudecode.SavedLine(title)
			if err != nil {
				return err
			}
			fmt.Println(string(line))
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
