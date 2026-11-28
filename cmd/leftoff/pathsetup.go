package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// profileMarker ends the one line leftoff adds to a shell's startup file,
// so it is never added twice and uninstall finds it.
const profileMarker = "# added by leftoff"

// shellProfile is the startup file of the user's shell (from $SHELL), where
// a PATH line takes effect in every new terminal, and the line for dir.
func shellProfile(goos, shell, home, dir string) (file, line string) {
	quoted := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(dir) + `"`
	export := "export PATH=" + strings.TrimSuffix(quoted, `"`) + `:$PATH" ` + profileMarker
	switch filepath.Base(shell) {
	case "zsh":
		return filepath.Join(home, ".zshrc"), export
	case "bash":
		if goos == "darwin" { // Terminal on macOS starts login shells
			return filepath.Join(home, ".bash_profile"), export
		}
		return filepath.Join(home, ".bashrc"), export
	case "fish":
		fishQuoted := "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(dir) + "'" // fish: only \ and ' are special in single quotes
		return filepath.Join(home, ".config", "fish", "conf.d", "leftoff.fish"), "fish_add_path -g " + fishQuoted + " " + profileMarker
	}
	return filepath.Join(home, ".profile"), export
}

// addToProfile adds the PATH line for dir to the shell's startup file,
// once. It reports the file, and whether it changed it.
func addToProfile(goos, shell, home, dir string) (string, bool, error) {
	file, line := shellProfile(goos, shell, home, dir)
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return file, false, err
	}
	if strings.Contains(string(data), line) {
		return file, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return file, false, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return file, false, err
	}
	sep := ""
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		sep = "\n"
	}
	if _, err := f.WriteString(sep + line + "\n"); err != nil {
		f.Close()
		return file, false, err
	}
	return file, true, f.Close()
}

// removeFromProfiles drops leftoff's PATH lines from the startup files it
// may have written. It returns the files it changed.
func removeFromProfiles(home string) []string {
	var changed []string
	for _, f := range []string{".zshrc", ".bashrc", ".bash_profile", ".profile"} {
		path := filepath.Join(home, f)
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), profileMarker) {
			continue
		}
		var keep []string
		for _, l := range strings.SplitAfter(string(data), "\n") {
			if !strings.HasSuffix(strings.TrimRight(l, "\r\n"), profileMarker) {
				keep = append(keep, l)
			}
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if os.WriteFile(path, []byte(strings.Join(keep, "")), info.Mode().Perm()) == nil {
			changed = append(changed, path)
		}
	}
	fish := filepath.Join(home, ".config", "fish", "conf.d", "leftoff.fish")
	if os.Remove(fish) == nil {
		changed = append(changed, fish)
	}
	return changed
}

// pathHint is printed after leftoff's folder was put on the PATH.
func pathHint(where string) string {
	return fmt.Sprintf("Added leftoff's folder to your PATH (%s). Terminals that are open now don't see it: open a new one", where)
}
