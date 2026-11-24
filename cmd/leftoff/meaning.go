package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/client"
	"github.com/arminmacx/leftoff-mem/internal/embed"
	"github.com/arminmacx/leftoff-mem/internal/helper"
)

// meaningTimeout bounds the talk with the helper; a reload takes well under it.
const meaningTimeout = 30 * time.Second

const meaningUsage = `usage: leftoff meaning check    test the search model's files and ask the running leftoff
       leftoff meaning repair   rewrite the model's files from the copy inside leftoff, then reload
       leftoff meaning retry    make the running leftoff load the model again now`

// meaningCommand handles "leftoff meaning check|repair|retry".
func meaningCommand(dir string, args []string) error {
	if len(args) != 1 {
		return errors.New(meaningUsage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), meaningTimeout)
	defer cancel()
	c := client.New(helper.Addr(), meaningTimeout)
	embed.SetDataDir(dir)

	switch args[0] {
	case "retry":
		st, err := c.Meaning(ctx, true)
		if err != nil {
			return notRunning(err)
		}
		return printMeaning(st)
	case "repair":
		fc, err := embed.Repair()
		if err != nil {
			fmt.Println("repair: FAILED:", err)
			return errors.New("the search model couldn't be repaired")
		}
		fmt.Println("repair: model files rewritten in", embed.Dir())
		if !fc.SpareOK {
			fmt.Println("note: the spare copy inside leftoff is damaged too; reinstall leftoff")
		}
		st, err := c.Meaning(ctx, true)
		if err != nil {
			fmt.Println("running leftoff: not reachable; it uses the repaired files when it next starts")
			return nil
		}
		return printMeaning(st)
	case "check":
	default:
		return errors.New(meaningUsage)
	}

	// 1. The model files, checked (and repaired) right here.
	start := time.Now()
	fc, err := embed.Check()
	if err != nil {
		fmt.Println("model files: FAILED:", err)
		fmt.Println("until it's fixed, searches use keywords only; nothing else is affected.")
		return errors.New("the search model can't be used")
	}
	switch {
	case fc.Repaired:
		fmt.Println("model files: were missing or damaged; rewritten from the copy inside leftoff in", embed.Dir())
	default:
		fmt.Println("model files: ok in", embed.Dir())
	}
	if !fc.SpareOK {
		fmt.Println("spare copy inside leftoff: DAMAGED (the files above still work; reinstall leftoff when convenient)")
	}
	if err := embed.Retry(); err != nil {
		fmt.Println("model: FAILED to load:", err)
		fmt.Println("what to do: leftoff meaning repair")
		return errors.New("the search model doesn't load")
	}
	v, err := embed.Vector(ctx, "checking that search by meaning works")
	if err != nil || len(v) != embed.Dim {
		return fmt.Errorf("model: loaded, but embedding a test sentence failed: %v", err)
	}
	fmt.Printf("model: ok (%s, loaded and tested in %d ms)\n", embed.ModelName, time.Since(start).Milliseconds())

	// 2. The running leftoff's own view.
	st, err := c.Meaning(ctx, false)
	if err != nil {
		fmt.Println("running leftoff: not reachable (it starts with your next AI session, or run: leftoff serve)")
		return nil
	}
	return printMeaning(st)
}

func notRunning(err error) error {
	if strings.Contains(err.Error(), "runs on the server") {
		return err // a paired computer: nothing is wrong here
	}
	return fmt.Errorf("leftoff isn't running or didn't answer (%v); it starts with your next AI session, or run: leftoff serve", err)
}

func printMeaning(st client.MeaningStatus) error {
	switch {
	case !st.Enabled:
		fmt.Println("running leftoff: search by meaning is switched off (dashboard → Settings → Search by meaning)")
	case st.Error != "":
		fmt.Printf("running leftoff: the model failed to load %s: %s\n", ago(st.ErrorAt), st.Error)
		fmt.Printf("it tries again by itself %s. To fix it now: leftoff meaning repair (or Try again in Settings)\n", in(st.RetryAt))
		return errors.New("search by meaning isn't working in the running leftoff")
	default:
		state := "not in memory now (it loads on the next search or new note)"
		if st.Loaded {
			state = "in memory"
		}
		fmt.Printf("running leftoff: no problem seen; %d of %d notes indexed; model %s\n", st.Indexed, st.Total, state)
	}
	return nil
}

func ago(t time.Time) string { return time.Since(t).Round(time.Second).String() + " ago" }

func in(t time.Time) string {
	if d := time.Until(t); d > 0 {
		return "in " + d.Round(time.Second).String()
	}
	return "on its next round"
}
