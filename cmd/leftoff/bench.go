package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// charsPerToken estimates tokens from characters. It is an approximation
// (English text and code average close to 4); the report says so.
const charsPerToken = 4.0

// benchMaxLine caps one transcript line read by bench.
const benchMaxLine = 64 << 20

type hookAttachment struct {
	Type       string `json:"type"`
	HookEvent  string `json:"hookEvent"`
	HookName   string `json:"hookName"`
	Command    string `json:"command"`
	Stdout     string `json:"stdout"`
	DurationMs int64  `json:"durationMs"`
	Content    any    `json:"content"`
}

type transcriptLine struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionId"`
	Attachment *hookAttachment `json:"attachment"`
}

type benchSource struct {
	sessions   int
	chars      []int
	durations  []int64
	firstShown time.Time
}

// injectedText returns what a SessionStart hook put into the model's
// context: JSON additionalContext, or plain stdout.
func injectedText(stdout string) string {
	s := strings.TrimSpace(stdout)
	if strings.HasPrefix(s, "{") {
		var out struct {
			HookSpecificOutput struct {
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if json.Unmarshal([]byte(s), &out) == nil {
			return out.HookSpecificOutput.AdditionalContext
		}
	}
	return s
}

func sourceName(command string) string {
	switch {
	case strings.Contains(command, "leftoff"):
		return "leftoff"
	case strings.Contains(command, "claude-mem"):
		return "claude-mem"
	}
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return "unknown"
	}
	return filepath.Base(fields[0])
}

// benchCommand reports how much text memory tools injected at session
// start, measured from Claude Code transcripts (SPEC.md §9.3).
func benchCommand(args []string) error {
	fset := flag.NewFlagSet("bench", flag.ContinueOnError)
	since := fset.Duration("since", 0, "only sessions newer than this (e.g. 72h); 0 = all")
	if err := fset.Parse(args); err != nil {
		return err
	}
	roots := fset.Args()
	if len(roots) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		roots = []string{filepath.Join(home, ".claude", "projects")}
	}
	cutoff := time.Time{}
	if *since > 0 {
		cutoff = time.Now().Add(-*since)
	}

	sources := map[string]*benchSource{}
	userMessages, userMessageChars, transcripts := 0, 0, 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
				return nil
			}
			if info, err := d.Info(); err != nil || info.ModTime().Before(cutoff) {
				return nil
			}
			transcripts++
			f, err := os.Open(path)
			if err != nil {
				return nil
			}
			defer f.Close()
			seenInSession := map[string]bool{}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1<<20), benchMaxLine)
			for sc.Scan() {
				line := sc.Bytes()
				if !strings.Contains(string(line), `"SessionStart`) {
					continue
				}
				var tl transcriptLine
				if json.Unmarshal(line, &tl) != nil || tl.Attachment == nil {
					continue
				}
				a := tl.Attachment
				switch {
				case a.Type == "hook_success" && a.HookEvent == "SessionStart":
					text := injectedText(a.Stdout)
					if text == "" {
						continue
					}
					name := sourceName(a.Command)
					src := sources[name]
					if src == nil {
						src = &benchSource{}
						sources[name] = src
					}
					if !seenInSession[name] {
						src.sessions++
						seenInSession[name] = true
					}
					src.chars = append(src.chars, len(text))
					src.durations = append(src.durations, a.DurationMs)
				case a.Type == "hook_system_message" && strings.HasPrefix(a.HookName, "SessionStart"):
					userMessages++
					if s, ok := a.Content.(string); ok {
						userMessageChars += len(s)
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	fmt.Printf("Text injected into the model's context at session start\n")
	fmt.Printf("(from %d Claude Code transcripts; tokens ≈ characters ÷ %.0f)\n\n", transcripts, charsPerToken)
	if len(sources) == 0 {
		fmt.Println("No SessionStart injections found.")
		return nil
	}
	names := make([]string, 0, len(sources))
	for n := range sources {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Printf("%-12s %8s %8s %10s %10s %10s %9s\n", "source", "sessions", "starts", "median≈tok", "mean≈tok", "max≈tok", "median ms")
	for _, n := range names {
		src := sources[n]
		chars := append([]int(nil), src.chars...)
		sort.Ints(chars)
		durs := append([]int64(nil), src.durations...)
		sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
		total := 0
		for _, c := range chars {
			total += c
		}
		mean := float64(total) / float64(len(chars))
		fmt.Printf("%-12s %8d %8d %10.0f %10.0f %10.0f %9d\n", n, src.sessions, len(chars),
			float64(chars[len(chars)/2])/charsPerToken, mean/charsPerToken, float64(chars[len(chars)-1])/charsPerToken, durs[len(durs)/2])
	}
	fmt.Printf("\nMessages shown to the user at session start (any tool): %d", userMessages)
	if userMessages > 0 {
		fmt.Printf(", %d characters in total", userMessageChars)
	}
	fmt.Println()
	return nil
}
