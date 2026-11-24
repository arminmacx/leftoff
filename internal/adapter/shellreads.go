package adapter

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

// MaxShellReads caps the files recorded as read from one shell command.
const MaxShellReads = 10

// shellReaders are programs whose file arguments are read and shown, mapped
// to their flags that take a separate value (SPEC.md §5.3g).
var shellReaders = map[string]map[string]bool{
	"cat":    nil,
	"tac":    nil,
	"nl":     {"-b": true, "-d": true, "-f": true, "-h": true, "-i": true, "-l": true, "-n": true, "-s": true, "-v": true, "-w": true},
	"head":   {"-n": true, "-c": true, "--lines": true, "--bytes": true},
	"tail":   {"-n": true, "-c": true, "--lines": true, "--bytes": true, "-s": true, "--sleep-interval": true, "--pid": true},
	"less":   {"-b": true, "-h": true, "-j": true, "-k": true, "-o": true, "-O": true, "-p": true, "-P": true, "-t": true, "-T": true, "-x": true, "-y": true, "-z": true},
	"more":   {"-n": true},
	"bat":    {"-r": true, "--line-range": true, "-l": true, "--language": true, "--style": true, "--theme": true, "-H": true, "--highlight-line": true},
	"batcat": {"-r": true, "--line-range": true, "-l": true, "--language": true, "--style": true, "--theme": true, "-H": true, "--highlight-line": true},
	"sed":    {"-e": true, "--expression": true, "-f": true, "--file": true, "-l": true, "--line-length": true},
}

// commandWrappers run the command that follows them, mapped to their own
// flags that take a separate value.
var commandWrappers = map[string]map[string]bool{
	"sudo":    {"-u": true, "-g": true, "-C": true, "-h": true, "-p": true, "-U": true, "-D": true, "-r": true, "-t": true},
	"env":     {"-u": true, "--unset": true, "-C": true, "--chdir": true, "-S": true, "--split-string": true},
	"time":    {"-f": true, "--format": true, "-o": true, "--output": true},
	"command": nil,
	"nice":    {"-n": true, "--adjustment": true},
	"nohup":   nil,
}

// shellKeywords can come before a command's program name.
var shellKeywords = map[string]bool{"do": true, "then": true, "else": true, "elif": true, "!": true, "if": true, "while": true, "until": true}

// ShellReads lists the existing files that a shell command line reads with
// a reading program, resolved against cwd (see SPEC.md §5.3g).
func ShellReads(commandLine, cwd string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	seen := map[string]bool{}
	add := func(w word) {
		p := w.text
		if !w.quotedStart && home != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			if cwd == "" {
				return
			}
			p = filepath.Join(cwd, p)
		}
		p = filepath.Clean(p)
		if len(p) > MaxPathBytes || seen[p] || len(out) >= MaxShellReads {
			return
		}
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			seen[p] = true
			out = append(out, p)
		}
	}
	top := cwd // the directory outside any ( … ) subshell
	for _, part := range splitShell(commandLine) {
		if part.depth == 0 {
			cwd = top
		}
		// Follow "cd dir" so later parts resolve where they really run; a cd
		// inside a subshell ends with it.
		if w := part.words; len(w) == 2 && w[0].text == "cd" && w[1].op == "" && cwd != "" {
			d := w[1].text
			if !filepath.IsAbs(d) {
				d = filepath.Join(cwd, d)
			}
			cwd = filepath.Clean(d)
			if part.depth == 0 {
				top = cwd
			}
			continue
		}
		readPart(part.words, add)
	}
	return out
}

// readPart handles one simple command: its input redirection and, when its
// program is a reader, its file arguments.
func readPart(part []word, add func(word)) {
	var args []word
	for i := 0; i < len(part); i++ {
		w := part[i]
		switch {
		case w.op == "<":
			if i+1 < len(part) && part[i+1].op == "" {
				add(part[i+1])
				i++
			}
		case w.op != "": // >, >>, 2> and the like: skip the target
			if i+1 < len(part) && part[i+1].op == "" {
				i++
			}
		default:
			args = append(args, w)
		}
	}
	// Skip VAR=value words and wrappers in front of the program.
	for len(args) > 0 {
		t := args[0].text
		if !args[0].quotedStart && strings.Contains(t, "=") && !strings.HasPrefix(t, "=") && !strings.HasPrefix(t, "-") {
			args = args[1:]
			continue
		}
		if !args[0].quotedStart && shellKeywords[t] {
			args = args[1:]
			continue
		}
		if valueFlags, ok := commandWrappers[filepath.Base(t)]; ok {
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(args[0].text, "-") { // the wrapper's own flags
				if valueFlags[args[0].text] && len(args) > 1 {
					args = args[1:]
				}
				args = args[1:]
			}
			continue
		}
		break
	}
	if len(args) == 0 {
		return
	}
	prog := filepath.Base(args[0].text)
	valueFlags, ok := shellReaders[prog]
	if !ok {
		return
	}
	rest := args[1:]
	if prog == "sed" && !sedOnlyPrints(rest) {
		return
	}
	scriptGiven := false // sed: the script came from -e/-f
	var files []word
	endOfFlags := false
	for i := 0; i < len(rest); i++ {
		t := rest[i].text
		if !endOfFlags && t == "--" {
			endOfFlags = true
			continue
		}
		if !endOfFlags && strings.HasPrefix(t, "-") && t != "-" {
			name := t
			if j := strings.Index(t, "="); j > 0 {
				name = t[:j]
			}
			if prog == "sed" && (name == "-e" || name == "--expression" || name == "-f" || name == "--file") {
				scriptGiven = true
			}
			if valueFlags[name] && !strings.Contains(t, "=") && i+1 < len(rest) {
				i++ // the flag's value
			}
			continue
		}
		if !endOfFlags && prog != "cat" && strings.HasPrefix(t, "+") {
			continue // a position (tail +5, less +G), not a file
		}
		files = append(files, rest[i])
	}
	if prog == "sed" && !scriptGiven && len(files) > 0 {
		files = files[1:] // the first word is the script
	}
	for _, f := range files {
		add(f)
	}
}

// sedOnlyPrints reports whether a sed call is a read (-n, no in-place edit).
func sedOnlyPrints(args []word) bool {
	quiet := false
	for _, a := range args {
		t := a.text
		if t == "--" {
			break
		}
		switch {
		case t == "-i" || strings.HasPrefix(t, "--in-place"):
			return false
		case strings.HasPrefix(t, "--"):
			if t == "--quiet" || t == "--silent" {
				quiet = true
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			// A short-flag group, read in order: e and f take the rest of
			// the group as their value, so only letters before them count.
		group:
			for _, f := range t[1:] {
				switch f {
				case 'e', 'f':
					break group
				case 'i':
					return false // in place, e.g. -ni or -ie
				case 'n':
					quiet = true
				}
			}
		}
	}
	return quiet
}

// word is one shell word or operator.
type word struct {
	text        string
	op          string // set for operators: "|", "&&", ";", "<", ">", ...
	quotedStart bool   // the word began inside quotes (no ~ expansion)
}

// shellPart is one simple command and how many ( … ) subshells it is in.
type shellPart struct {
	words []word
	depth int
}

// splitShell tokenizes a command line with shell quoting and splits it into
// simple commands at |, ||, &&, ;, &, newlines, backticks and the brackets
// of subshells and groups. Redirections stay as operator words; comments and
// here-document bodies are dropped.
func splitShell(s string) []shellPart {
	var parts []shellPart
	var cur []word
	var b strings.Builder
	inWord, quotedStart := false, false
	depth := 0
	var heredocs []string // delimiters of here-documents whose bodies start at the next newline
	wantDelim := false    // the next word is a here-document delimiter
	endWord := func() {
		if !inWord {
			return
		}
		if wantDelim {
			heredocs = append(heredocs, b.String())
			wantDelim = false
		} else {
			cur = append(cur, word{text: b.String(), quotedStart: quotedStart})
		}
		b.Reset()
		inWord, quotedStart = false, false
	}
	endPart := func() {
		endWord()
		if len(cur) > 0 {
			parts = append(parts, shellPart{words: cur, depth: depth})
			cur = nil
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			if !inWord {
				inWord, quotedStart = true, true
			}
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				b.WriteString(s[i+1:])
				i = len(s)
			} else {
				b.WriteString(s[i+1 : i+1+j])
				i += j + 1
			}
		case c == '"':
			if !inWord {
				inWord, quotedStart = true, true
			}
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				b.WriteByte(s[i])
			}
		case c == '\\':
			if i+1 < len(s) {
				i++
				if s[i] != '\n' { // a backslash-newline joins lines
					inWord = true
					b.WriteByte(s[i])
				}
			}
		case c == '#' && !inWord:
			// A comment runs to the end of the line.
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case c == ' ' || c == '\t':
			endWord()
		case c == '\n':
			endPart()
			// Here-document bodies follow this line: skip each up to the
			// line holding only its delimiter (tabs allowed, for <<-).
			for _, delim := range heredocs {
				for i+1 < len(s) {
					end := strings.IndexByte(s[i+1:], '\n')
					line := s[i+1:]
					if end >= 0 {
						line = s[i+1 : i+1+end]
					}
					if end < 0 {
						i = len(s)
					} else {
						i += end + 1
					}
					if strings.TrimLeft(line, "\t") == delim {
						break
					}
				}
			}
			heredocs = nil
		case c == '(':
			endPart()
			depth++
		case c == ')':
			endPart()
			if depth > 0 {
				depth--
			}
		case c == ';' || c == '|' || c == '&' || c == '`':
			endPart()
		case (c == '{' || c == '}') && !inWord && (i+1 == len(s) || strings.IndexByte(" \t\n;", s[i+1]) >= 0):
			endPart() // a group's bracket; {a,b} brace words stay words
		case c == '<' || c == '>':
			// A file-descriptor number right before it belongs to the operator.
			if inWord && isDigits(b.String()) {
				b.Reset()
				inWord = false
			}
			endWord()
			op := string(c)
			if i+1 < len(s) && (s[i+1] == '>' || s[i+1] == '&' || s[i+1] == '<') {
				op += string(s[i+1])
				i++
			}
			switch {
			case op == "<<" && i+1 < len(s) && s[i+1] == '<':
				i++ // <<< here-string: its word is text, not a file
				op = ">"
			case op == "<<":
				if i+1 < len(s) && s[i+1] == '-' {
					i++
				}
				wantDelim = true
				continue
			case op == "<&" || op == ">&":
				op = ">" // fd copies: skip the next word, never a read
			}
			cur = append(cur, word{op: op})
		default:
			inWord = true
			b.WriteByte(c)
		}
	}
	endPart()
	return parts
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ShellReadEvents returns one file_read event per file the shell command
// reads (ShellReads), carrying base's tool, session, project, time and turn.
func ShellReadEvents(base event.Event, command, cwd string) []event.Event {
	var out []event.Event
	for _, p := range ShellReads(command, cwd) {
		out = append(out, event.Event{V: base.V, Tool: base.Tool, Session: base.Session, Project: base.Project,
			At: base.At, Turn: base.Turn, Kind: event.FileRead, Path: p, ToolName: base.ToolName})
	}
	return out
}
