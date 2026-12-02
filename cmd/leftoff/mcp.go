package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/client"
	"github.com/arminmacx/leftoff/internal/current"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/store"
)

// MCPCallTimeout bounds each tool call, helper start included.
const MCPCallTimeout = 10 * time.Second

// MCP tool defaults.
const (
	mcpDefaultSearchLimit = 10
	mcpDefaultSpan        = 3
)

type mcpServer struct {
	dir, addr, tool, project string
	root                     string // the project folder as found, for reading its code
}

// readOnlyMCPTools only read leftoff's memory and code map (Copilot
// approves them per folder: copilot.Approve).
var readOnlyMCPTools = []string{"resume", "search", "get", "timeline", "code"}

// Tool annotations (MCP): the memory tools only read leftoff's memory;
// save only adds to it. Neither reaches outside leftoff.
var (
	closedWorld  = false
	additiveOnly = false
	readOnlyTool = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closedWorld}
	saveTool     = &mcp.ToolAnnotations{DestructiveHint: &additiveOnly, OpenWorldHint: &closedWorld}
)

func (m *mcpServer) client(ctx context.Context) (*client.Client, error) {
	if err := helper.Ensure(ctx, m.dir, m.addr, MCPCallTimeout); err != nil {
		return nil, err
	}
	return client.New(m.addr, MCPCallTimeout), nil
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func hitLines(hits []store.SearchHit) string {
	if len(hits) == 0 {
		return "No notes found."
	}
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "#%d [%s] %s · %s\n", h.ID, h.Type, h.CreatedAt.Local().Format("2006-01-02"), h.Title)
	}
	return b.String()
}

type resumeIn struct{}

type searchIn struct {
	Query string `json:"query,omitempty" jsonschema:"words to look for; empty lists the newest notes"`
	Type  string `json:"type,omitempty" jsonschema:"only notes of this type: progress, change, bugfix, decision, gotcha, discovery, todo, note, commit"`
	Limit int    `json:"limit,omitempty" jsonschema:"most results to return (default 10, max 100)"`
}

type getIn struct {
	IDs []int64 `json:"ids" jsonschema:"note IDs from search or timeline results"`
}

type timelineIn struct {
	ID     int64 `json:"id" jsonschema:"note ID to centre on"`
	Before int   `json:"before,omitempty" jsonschema:"notes before it (default 3)"`
	After  int   `json:"after,omitempty" jsonschema:"notes after it (default 3)"`
}

type saveIn struct {
	Title string   `json:"title" jsonschema:"one line, at most 80 characters"`
	Body  string   `json:"body,omitempty" jsonschema:"details worth remembering"`
	Type  string   `json:"type,omitempty" jsonschema:"decision, bugfix, gotcha, discovery, todo or note (default note)"`
	Files []string `json:"files,omitempty" jsonschema:"related file paths"`
}

// mcpCommand serves leftoff's MCP tools on stdin/stdout for one AI tool.
func mcpCommand(dir string, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	tool := fs.String("tool", "", "ID of the AI tool this server is for, e.g. claude-code")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tool == "" {
		return errors.New("mcp needs -tool, e.g. -tool claude-code")
	}
	// The same project rule as the tool's hooks. Only the tool's own
	// variable counts: one tool started from inside another inherits the
	// other's variables. agy starts MCP servers in the project folder.
	var project string
	switch *tool {
	case claudecode.Tool:
		project = os.Getenv("CLAUDE_PROJECT_DIR")
	case copilot.Tool:
		project = os.Getenv("COPILOT_PROJECT_DIR")
	}
	if project == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		project = wd
	}
	m := &mcpServer{dir: dir, addr: helper.Addr(), tool: *tool, project: store.NormalizeProject(project), root: project}

	server := mcp.NewServer(&mcp.Implementation{Name: "leftoff", Version: version}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "resume",
		Annotations: readOnlyTool,
		Description: "Where the last session in this project stopped: goal, last message, open tasks, failing commands, recent notes. Only needed when no leftoff memory was given at session start: it returns that same memory.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ resumeIn) (*mcp.CallToolResult, any, error) {
		c, err := m.client(ctx)
		if err != nil {
			return nil, nil, err
		}
		card, err := c.Resume(ctx, m.project, m.tool, current.Get(m.dir, m.tool, m.project))
		if errors.Is(err, client.ErrPrivate) {
			return text("This folder is private: leftoff records nothing here."), nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if card == "" {
			card = "No earlier sessions in this project."
		}
		return text(card), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search",
		Annotations: readOnlyTool,
		Description: "Search this project's memory. Returns one compact line per note (ID, type, date, title); fetch full notes with get.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, any, error) {
		c, err := m.client(ctx)
		if err != nil {
			return nil, nil, err
		}
		limit := in.Limit
		if limit <= 0 {
			limit = mcpDefaultSearchLimit
		}
		hits, err := c.Search(ctx, store.SearchQuery{Text: in.Query, Type: in.Type, Project: m.project, Tool: m.tool, Limit: limit})
		if err != nil {
			return nil, nil, err
		}
		return text(hitLines(hits)), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get",
		Annotations: readOnlyTool,
		Description: "Full text of notes by ID. Ask for several IDs in one call.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, any, error) {
		c, err := m.client(ctx)
		if err != nil {
			return nil, nil, err
		}
		notes, err := c.GetNotes(ctx, in.IDs, m.tool)
		if err != nil {
			return nil, nil, err
		}
		if len(notes) == 0 {
			return text("No notes with those IDs."), nil, nil
		}
		var b strings.Builder
		for _, n := range notes {
			fmt.Fprintf(&b, "#%d [%s] %s\n%s · %s\n", n.ID, n.Type, n.Title, n.CreatedAt.Local().Format("2006-01-02 15:04"), n.Tool)
			if len(n.Files) > 0 {
				fmt.Fprintf(&b, "Files: %s\n", strings.Join(n.Files, ", "))
			}
			if n.Body != "" {
				fmt.Fprintf(&b, "\n%s\n", n.Body)
			}
			b.WriteString("\n")
		}
		return text(b.String()), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "timeline",
		Annotations: readOnlyTool,
		Description: "Notes written just before and after a given note in the same project, oldest first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in timelineIn) (*mcp.CallToolResult, any, error) {
		c, err := m.client(ctx)
		if err != nil {
			return nil, nil, err
		}
		before, after := in.Before, in.After
		if before == 0 {
			before = mcpDefaultSpan
		}
		if after == 0 {
			after = mcpDefaultSpan
		}
		hits, err := c.Timeline(ctx, in.ID, before, after, m.tool)
		if err != nil {
			return nil, nil, err
		}
		return text(hitLines(hits)), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "save",
		Annotations: saveTool,
		Description: "Save something worth remembering in this project's memory (a decision, a gotcha, a fact about the code).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in saveIn) (*mcp.CallToolResult, any, error) {
		c, err := m.client(ctx)
		if err != nil {
			return nil, nil, err
		}
		typ := in.Type
		if typ == "" {
			typ = "note"
		}
		n, err := c.CreateNote(ctx, store.NewNote{
			Project: m.project, Tool: m.tool, Type: typ, Title: in.Title, Body: in.Body, Files: in.Files, Source: store.SourceExplicit,
		})
		if err != nil {
			return nil, nil, err
		}
		return text(fmt.Sprintf("Saved #%d.", n.ID)), nil, nil
	})
	addCodeTool(server, m)
	return server.Run(context.Background(), &mcp.StdioTransport{})
}
