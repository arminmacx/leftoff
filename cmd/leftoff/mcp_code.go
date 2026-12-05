package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/arminmacx/leftoff/internal/codemap"
	codemaprun "github.com/arminmacx/leftoff/internal/codemap/run"
	"github.com/arminmacx/leftoff/internal/settings"
)

// How much one code answer holds (it goes into the AI's context).
const (
	codeFindLimit    = 10 // definitions listed by find
	codeUseLimit     = 12 // callers or calls listed
	codeOutsideLimit = 8  // library calls named
	codeMemberLimit  = 20 // a class's methods listed
	codeChangeLimit  = 5  // recorded changes listed
)

// codeFreshEvery: the project's files are checked for changes before an
// answer at most this often (a check reads only what changed).
const codeFreshEvery = 5 * time.Second

type codeIn struct {
	Ask  string `json:"ask,omitempty" jsonschema:"explain (default), find, callers or calls"`
	Name string `json:"name" jsonschema:"a function, method, class or type: run, Server.Start, or part of a name"`
	Path string `json:"path,omitempty" jsonschema:"the file, when several definitions share the name"`
}

// codeTool answers questions about the project's code from the code map.
type codeTool struct {
	m       *mcpServer
	mu      sync.Mutex
	checked time.Time
}

const codeDescription = "Look up this project's code without reading files: explain (where a function, class or type is, its signature, what calls it, what it calls, its recorded changes), find, callers or calls. Answers give file:line ranges: read only those lines if you need the code. \"maybe\" marks a call through a value whose type isn't known."

func addCodeTool(server *mcp.Server, m *mcpServer) {
	c := &codeTool{m: m}
	mcp.AddTool(server, &mcp.Tool{Name: "code", Annotations: readOnlyTool, Description: codeDescription},
		func(ctx context.Context, _ *mcp.CallToolRequest, in codeIn) (*mcp.CallToolResult, any, error) {
			answer, err := c.answer(ctx, in)
			if err != nil {
				return nil, nil, err
			}
			return text(answer), nil, nil
		})
}

func (c *codeTool) answer(ctx context.Context, in codeIn) (string, error) {
	ask := strings.ToLower(strings.TrimSpace(in.Ask))
	switch ask {
	case "", "explain", "find", "callers", "calls":
	default:
		return fmt.Sprintf("Unknown question %q: use explain, find, callers or calls.", in.Ask), nil
	}
	if _, err := codemaprun.Exe(); err != nil {
		return "leftoff's code map isn't installed with this version of leftoff.", nil
	}
	if prefs, err := settings.LoadWithServer(c.m.dir); err != nil || prefs.IsIgnored(c.m.root) {
		if err == nil { // made private: a code map read earlier goes
			if db, err := codemap.Open(ctx, c.m.dir); err == nil {
				db.DropProject(ctx, c.m.project)
				db.Close()
			}
		}
		return "This folder is private: leftoff reads nothing here.", nil // or its settings are unreadable: the same caution
	}
	building := c.refresh(ctx)
	db, err := codemap.Open(ctx, c.m.dir)
	if errors.Is(err, codemap.ErrNewer) {
		return "leftoff was updated after this AI session started, and this session still runs the older version. Start a new session to use the code map; until then, read the files.", nil
	}
	if err != nil {
		return "", err
	}
	defer db.Close()
	st, err := db.ProjectStatus(ctx, c.m.project)
	if err != nil {
		return "", err
	}
	if st.State == "" {
		return "The code map of this project is being built; ask again in a moment, or read the files meanwhile.", nil
	}
	note := ""
	switch {
	case st.State == "indexing":
		note = fmt.Sprintf("\n(The code map is still being built: %d of %d files read; answers may be incomplete.)", st.Done, st.Total)
	case building:
		note = "\n(The code map is being updated right now; a file changed in the last seconds may not be in this answer yet.)"
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return "Say which name to look up.", nil
	}
	syms, err := db.Find(ctx, c.m.project, name, projectPath(c.m.root, in.Path), codeFindLimit+1)
	if err != nil {
		return "", err
	}
	if len(syms) == 0 {
		return fmt.Sprintf("Nothing named %q in this project's code map (%d files read). Try part of the name.%s", name, st.Files, note), nil
	}
	if ask == "find" || len(syms) > 1 && !allSameDefinition(syms) {
		return findAnswer(syms, ask != "find") + note, nil
	}
	s := syms[0]
	var b strings.Builder
	switch ask {
	case "callers":
		writeSym(&b, s, false)
		err = c.writeCallers(ctx, &b, db, s)
	case "calls":
		writeSym(&b, s, false)
		err = c.writeCalls(ctx, &b, db, s)
	case "", "explain":
		writeSym(&b, s, true)
		if err = c.writeMembers(ctx, &b, db, s); err == nil {
			if err = c.writeCallers(ctx, &b, db, s); err == nil {
				if err = c.writeCalls(ctx, &b, db, s); err == nil {
					err = c.writeChanges(ctx, &b, db, s)
				}
			}
		}
	}
	if err != nil {
		return "", err
	}
	return strings.TrimRight(b.String(), "\n") + note, nil
}

// refresh reads the project's changed files before an answer (at most
// every codeFreshEvery); it reports whether reading is still under way.
func (c *codeTool) refresh(ctx context.Context) bool {
	c.mu.Lock()
	due := time.Since(c.checked) >= codeFreshEvery
	if due {
		c.checked = time.Now()
	}
	c.mu.Unlock()
	if !due || c.m.root == "" {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, codemaprun.RefreshLimit)
	defer cancel()
	err := codemaprun.Refresh(rctx, c.m.dir, c.m.root)
	return errors.Is(err, codemaprun.ErrBusy) || err != nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
}

// projectPath is a file the AI named (absolute, relative, with \ on
// Windows) as the code map stores it: relative to the project, with /.
func projectPath(root, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) && root != "" {
		if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			p = rel
		}
	}
	p = strings.ReplaceAll(filepath.ToSlash(p), `\`, "/")
	return strings.TrimPrefix(p, "./")
}

// allSameDefinition: several hits can be one definition seen twice (a
// name and its qualified name); different files or lines are different.
func allSameDefinition(syms []codemap.Sym) bool {
	for _, s := range syms[1:] {
		if s.ID != syms[0].ID {
			return false
		}
	}
	return true
}

func findAnswer(syms []codemap.Sym, ambiguous bool) string {
	var b strings.Builder
	if ambiguous {
		b.WriteString("Several definitions match; ask again with path (or a fuller name):\n")
	}
	for i, s := range syms {
		if i == codeFindLimit {
			b.WriteString("… more: use a fuller name\n")
			break
		}
		writeSym(&b, s, false)
	}
	return strings.TrimRight(b.String(), "\n")
}

func writeSym(b *strings.Builder, s codemap.Sym, detail bool) {
	fmt.Fprintf(b, "%s %s  %s:%d-%d\n", s.Kind, s.Qname, s.Path, s.Start, s.End)
	if detail {
		fmt.Fprintf(b, "  %s\n", s.Signature)
		if s.Doc != "" {
			fmt.Fprintf(b, "  %s\n", s.Doc)
		}
	}
}

func (c *codeTool) writeMembers(ctx context.Context, b *strings.Builder, db *codemap.DB, s codemap.Sym) error {
	ms, err := db.Members(ctx, s)
	if err != nil || len(ms) == 0 {
		return err
	}
	var parts []string
	for i, m := range ms {
		if i == codeMemberLimit {
			parts = append(parts, fmt.Sprintf("… %d more", len(ms)-codeMemberLimit))
			break
		}
		parts = append(parts, fmt.Sprintf("%s :%d", m.Name, m.Start))
	}
	fmt.Fprintf(b, "members: %s\n", strings.Join(parts, " · "))
	return nil
}

func (c *codeTool) writeCallers(ctx context.Context, b *strings.Builder, db *codemap.DB, s codemap.Sym) error {
	uses, total, err := db.Callers(ctx, c.m.project, s, codeUseLimit)
	if err != nil {
		return err
	}
	if total == 0 {
		b.WriteString("callers: none found in the project\n")
		return nil
	}
	fmt.Fprintf(b, "callers (%d):\n", total)
	for _, u := range uses {
		in := u.In
		if in == "" {
			in = "top level"
		}
		fmt.Fprintf(b, "  %s:%d in %s%s\n", u.Path, u.Line, in, maybe(u.Certainty))
	}
	if total > len(uses) {
		fmt.Fprintf(b, "  … %d more\n", total-len(uses))
	}
	return nil
}

func (c *codeTool) writeCalls(ctx context.Context, b *strings.Builder, db *codemap.DB, s codemap.Sym) error {
	uses, vague, outside, err := db.Calls(ctx, c.m.project, s)
	if err != nil {
		return err
	}
	if len(uses) > 0 {
		b.WriteString("calls:\n")
		for i, u := range uses {
			if i == codeUseLimit {
				fmt.Fprintf(b, "  … %d more\n", len(uses)-codeUseLimit)
				break
			}
			fmt.Fprintf(b, "  %s  %s:%d%s\n", u.Target.Qname, u.Target.Path, u.Target.Start, maybe(u.Certainty))
		}
	}
	if len(vague) > 0 {
		fmt.Fprintf(b, "calls through values of unknown type: %s\n", strings.Join(vague, ", "))
	}
	if len(outside) > 0 {
		shown := outside
		if len(shown) > codeOutsideLimit {
			shown = append(shown[:codeOutsideLimit:codeOutsideLimit], "…")
		}
		fmt.Fprintf(b, "calls outside the project: %s\n", strings.Join(shown, ", "))
	}
	return nil
}

func (c *codeTool) writeChanges(ctx context.Context, b *strings.Builder, db *codemap.DB, s codemap.Sym) error {
	cs, err := db.ChangesOf(ctx, c.m.project, s.Path, s.Qname, codeChangeLimit)
	if err != nil || len(cs) == 0 {
		return err
	}
	b.WriteString("changes:\n")
	for _, ch := range cs {
		by := ch.Tool
		if by == "" {
			by = "outside an AI session"
		}
		fmt.Fprintf(b, "  %s %s by %s\n", ch.At.Format("2006-01-02 15:04"), ch.Change, by)
	}
	return nil
}

func maybe(certainty string) string {
	if certainty == codemap.Unclear {
		return " (maybe)"
	}
	return ""
}
