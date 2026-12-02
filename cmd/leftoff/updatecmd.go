package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/update"
	"golang.org/x/term"
)

// updateTimeout bounds the whole download.
const updateTimeout = 5 * time.Minute

// updateCommand replaces this leftoff with the newest release, where it
// is installed (any terminal works, also `! leftoff update` inside an AI
// tool), then lets the new version take over: it stops the helper (the
// next hook starts the new one) and connects the tools again, so their
// hooks and Claude Code's plugin match the new version.
func updateCommand(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only say whether a newer leftoff is out")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, ok := update.Parse(version); !ok {
		return fmt.Errorf("this is a development build (%s); install a release from https://github.com/%s/releases", version, update.Repo)
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
	defer cancel()
	latest, err := update.Latest(ctx, version)
	if errors.Is(err, update.ErrNoReleases) {
		fmt.Printf("You have leftoff %s. GitHub doesn't show leftoff's releases to this computer yet (the project isn't public), so leftoff can't tell whether a newer version is out.\nNew versions are on https://github.com/%s/releases for people who can open it.\n", version, update.Repo)
		return nil
	}
	if err != nil {
		return fmt.Errorf("couldn't look for a newer leftoff: %w", err)
	}
	if !update.Newer(latest, version) {
		fmt.Printf("leftoff %s is the newest version.\n", version)
		return nil
	}
	if *check {
		fmt.Printf("leftoff %s is out (you have %s). Run `leftoff update` to get it.\n", latest, version)
		return nil
	}

	names := []string{"leftoff"}
	if runtime.GOOS == "windows" {
		names = []string{"leftoff.exe", windowlessName}
	}
	home, err := installedHome(names[0])
	if err != nil {
		return err
	}
	// Staged next to the programs: the same disk for the final rename, and
	// a folder programs may run from (/tmp may not allow that).
	tmp, err := os.MkdirTemp(home, ".leftoff-update-")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("can't write to %s; update leftoff the way you installed it there: %w", home, err)
		}
		return err
	}
	defer os.RemoveAll(tmp)
	label := fmt.Sprintf("Downloading leftoff %s", latest)
	var progress func(done, total int64)
	bar := &progressBar{out: os.Stdout, label: label}
	if term.IsTerminal(int(os.Stdout.Fd())) {
		bar.cols, _, _ = term.GetSize(int(os.Stdout.Fd()))
		bar.start()
		progress = bar.update
	} else {
		fmt.Println(label + "…")
	}
	got, err := update.Download(ctx, latest, runtime.GOOS, runtime.GOARCH, tmp, names, []string{indexerName(runtime.GOOS)}, progress)
	if progress != nil {
		bar.finish()
	}
	if err != nil {
		return err
	}
	// The new program must run before it replaces this one.
	out, err := exec.Command(got[names[0]], "version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "leftoff "+latest {
		return fmt.Errorf("the downloaded leftoff didn't start (%v %q); nothing was changed", err, strings.TrimSpace(string(out)))
	}

	swap := names
	if _, ok := got[indexerName(runtime.GOOS)]; ok { // the code map's reader, from versions that have it
		swap = append(append([]string{}, names...), indexerName(runtime.GOOS))
	}
	if err := swapPrograms(home, got, swap); err != nil {
		return err
	}
	fmt.Printf("leftoff %s is installed in %s.\n", latest, home)

	restart := stopHelper()
	newExe := filepath.Join(home, names[0])
	claudeUpdated := false
	for _, t := range connectedTools(dir) {
		cmdArgs := []string{}
		if explicitDir {
			cmdArgs = append(cmdArgs, "-data-dir", dir)
		}
		cmdArgs = append(cmdArgs, "connect", t.id)
		if out, err := exec.Command(newExe, cmdArgs...).CombinedOutput(); err != nil {
			fmt.Printf("Couldn't update leftoff in %s (%v): %s\nRun `leftoff connect %s` to try again.\n", t.name, err, strings.TrimSpace(string(out)), t.id)
			continue
		}
		fmt.Printf("Updated leftoff in %s.\n", t.name)
		claudeUpdated = claudeUpdated || t.id == claudecode.Tool
	}
	if restart { // it ran (an AI tool started it): the dashboard stays up, now on the new version
		if err := helper.StartProgram(filepath.Join(home, names[len(names)-1]), dir, helper.Addr()); err != nil {
			fmt.Printf("Couldn't start the new version (%v); it starts with your next AI session.\n", err)
		} else {
			fmt.Println("leftoff runs again, on the new version.")
		}
	}
	// After the helper is back: this asks GitHub and may take a moment.
	// The plugin from GitHub always uses the default data folder.
	if settings, err := claudecode.SettingsPath(); err == nil && claudeUpdated && !explicitDir {
		refreshGitHubPlugin(settings, newExe)
	}
	fmt.Println("Done. AI sessions that are already open keep the old memory tools until you start a new one.")
	return nil
}

// installedHome is the folder of the installed leftoff, which an update
// replaces: leftoff's own folder when it is there, else the folder of this
// program when that is on the PATH (a package manager, LEFTOFF_BIN). A copy
// run from a download is never the one updated, so the tools keep pointing
// at the installed one.
func installedHome(name string) (string, error) {
	dir, err := installDir(runtime.GOOS)
	if err != nil {
		return "", err
	}
	if fileExists(filepath.Join(dir, name)) {
		return dir, nil
	}
	exe, err := executable()
	if err != nil {
		return "", err
	}
	if here := filepath.Dir(exe); onPath(here) {
		return here, nil
	}
	return "", errors.New("leftoff isn't installed yet: run `leftoff install` first")
}

// swapPrograms puts the new programs in place of the old ones in home.
// Elsewhere a rename replaces a running program. On Windows the running
// one is renamed aside first (it can't be replaced), and put back if the
// new one can't take its place, so leftoff is never left missing.
func swapPrograms(home string, staged map[string]string, names []string) error {
	type swapped struct{ dest, aside string }
	var done []swapped
	undo := func() {
		for i := len(done) - 1; i >= 0; i-- {
			if done[i].aside != "" {
				os.Remove(done[i].dest)
				os.Rename(done[i].aside, done[i].dest)
			}
		}
	}
	for _, name := range names {
		dest := filepath.Join(home, name)
		aside := ""
		if runtime.GOOS == "windows" && fileExists(dest) {
			aside = filepath.Join(home, fmt.Sprintf("%s.old-%d.exe", strings.TrimSuffix(name, ".exe"), time.Now().UnixNano()))
			if err := os.Rename(dest, aside); err != nil {
				undo()
				return fmt.Errorf("moving the running %s aside: %w; nothing was changed", name, err)
			}
		}
		if err := os.Rename(staged[name], dest); err != nil {
			if aside != "" {
				os.Rename(aside, dest)
			}
			undo()
			return fmt.Errorf("replacing %s: %w; nothing was changed", dest, err)
		}
		done = append(done, swapped{dest, aside})
	}
	return nil
}

// indexerName is the file name of leftoff-index, which reads code into the
// code map; it sits next to leftoff (internal/codemap/run).
func indexerName(goos string) string {
	if goos == "windows" {
		return "leftoff-index.exe"
	}
	return "leftoff-index"
}
