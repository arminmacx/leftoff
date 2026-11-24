package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Graph limits.
const (
	// MaxGraphNotes caps the notes in one graph (newest first); the files,
	// sessions and projects they touch come with them.
	MaxGraphNotes = 2000
)

// Kinds of graph nodes.
const (
	GraphNote    = "note"
	GraphFile    = "file"
	GraphSession = "session"
	GraphProject = "project"
)

// GraphNode is one dot in the memory graph.
type GraphNode struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`           // note, file, session or project
	Label   string    `json:"label"`          // what the dot is called
	Type    string    `json:"type,omitempty"` // note type, for notes
	Tool    string    `json:"tool,omitempty"` // for notes and sessions
	Project string    `json:"project"`        // project key
	At      time.Time `json:"at"`             // newest time the node was touched
	Ref     string    `json:"ref,omitempty"`  // note ID, file path or session ID
	// Started is when a session began (sessions only).
	Started *time.Time `json:"started,omitempty"`
}

// GraphEdge links two nodes by ID.
type GraphEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// Graph is the memory graph: notes linked to the files they name and the
// session that wrote them; sessions (or notes without one) to their project.
type Graph struct {
	Nodes     []GraphNode `json:"nodes"`
	Edges     []GraphEdge `json:"edges"`
	Truncated bool        `json:"truncated"` // more than MaxGraphNotes notes matched
}

// GraphQuery selects what the graph shows.
type GraphQuery struct {
	Project string    // project key; empty means every project
	Since   time.Time // zero means all time
}

// MemoryGraph builds the graph from what leftoff already records. Nothing is
// stored for it: every link comes from a note's files, session and project.
func (s *Store) MemoryGraph(ctx context.Context, userID int64, q GraphQuery) (*Graph, error) {
	project := ""
	if q.Project != "" {
		project = NormalizeProject(q.Project)
	}
	since := int64(0)
	if !q.Since.IsZero() {
		since = q.Since.UnixMilli()
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT n.id, p.key, p.name, n.tool, n.session, n.type, n.title, n.files, n.created_at,
       coalesce(se.started_at, 0)
FROM notes n JOIN projects p ON p.id = n.project_id
LEFT JOIN sessions se ON se.user_id = n.user_id AND se.tool = n.tool AND se.tool_session = n.session AND n.session <> ''
WHERE n.user_id = ? AND (? = '' OR p.key = ?) AND n.created_at >= ?
ORDER BY n.created_at DESC, n.id DESC
LIMIT ?`, userID, project, project, since, MaxGraphNotes+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	g := &Graph{Nodes: []GraphNode{}, Edges: []GraphEdge{}}
	index := map[string]int{} // node ID -> position in g.Nodes
	// touch adds a node once and keeps its newest time.
	touch := func(n GraphNode) {
		if i, ok := index[n.ID]; ok {
			if n.At.After(g.Nodes[i].At) {
				g.Nodes[i].At = n.At
			}
			return
		}
		index[n.ID] = len(g.Nodes)
		g.Nodes = append(g.Nodes, n)
	}
	seenEdge := map[GraphEdge]bool{}
	link := func(a, b string) {
		e := GraphEdge{Source: a, Target: b}
		if !seenEdge[e] {
			seenEdge[e] = true
			g.Edges = append(g.Edges, e)
		}
	}

	count := 0
	for rows.Next() {
		var id, created, started int64
		var key, name, tool, session, typ, title, filesJSON string
		if err := rows.Scan(&id, &key, &name, &tool, &session, &typ, &title, &filesJSON, &created, &started); err != nil {
			return nil, err
		}
		count++
		if count > MaxGraphNotes {
			g.Truncated = true
			break
		}
		at := time.UnixMilli(created).UTC()
		noteID := fmt.Sprintf("n:%d", id)
		touch(GraphNode{ID: noteID, Kind: GraphNote, Label: title, Type: typ, Tool: tool, Project: key, At: at, Ref: fmt.Sprint(id)})

		// Every project is a hub that its sessions (or loose notes) hang off.
		projectID := "p:" + key
		touch(GraphNode{ID: projectID, Kind: GraphProject, Label: name, Project: key, At: at, Ref: key})

		if session != "" {
			sid := "s:" + tool + ":" + session
			sn := GraphNode{ID: sid, Kind: GraphSession, Label: tool + " session", Tool: tool, Project: key, At: at, Ref: session}
			if started > 0 {
				t := time.UnixMilli(started).UTC()
				sn.Started = &t
			}
			touch(sn)
			link(noteID, sid)
			link(sid, projectID)
		} else {
			link(noteID, projectID)
		}

		var files []string
		if err := json.Unmarshal([]byte(filesJSON), &files); err != nil {
			return nil, fmt.Errorf("store: note %d files: %w", id, err)
		}
		for _, f := range files {
			fid := "f:" + key + "|" + f
			touch(GraphNode{ID: fid, Kind: GraphFile, Label: f, Project: key, At: at, Ref: f})
			link(noteID, fid)
		}
	}
	return g, rows.Err()
}
