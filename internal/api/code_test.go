package api

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/codemap/index"
	"github.com/arminmacx/leftoff/internal/settings"
)

// The dashboard reads this computer's code map: status, the most called,
// a search, one definition with its callers and calls; nothing for a
// private folder, and nothing on a leftoff server.
func TestCodeRoutes(t *testing.T) {
	h, s := newDashboard(t)
	root := t.TempDir()
	files := map[string]string{
		"store/store.go": "package store\n\n// Open opens it.\nfunc Open() int { return helper() }\n\nfunc helper() int { return 1 }\n\nconst Limit = 3\n\ntype Box struct{}\n",
		"app/main.go":    "package main\n\nimport \"example.com/x/store\"\n\nfunc main() { store.Open(); store.Open() }\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	q := url.QueryEscape(root)
	if w := do(t, h, "GET", "/api/v1/code/status?project="+q, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":""`) {
		t.Fatalf("status before any read: %d %s", w.Code, w.Body)
	}
	if _, err := index.Run(context.Background(), index.Options{DataDir: s.Dir(), Root: root}); err != nil {
		t.Fatal(err)
	}
	var st struct {
		State          string
		Files, Symbols int
	}
	w := do(t, h, "GET", "/api/v1/code/status?project="+q, "")
	json.Unmarshal(w.Body.Bytes(), &st)
	if st.State != "ready" || st.Files != 2 || st.Symbols != 5 {
		t.Fatalf("status: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/code/find?project="+q, ""); !strings.Contains(w.Body.String(), `"qname":"Open","path":"store/store.go","start":4,"end":4,"sure":2,"total":2`) {
		t.Fatalf("most called: %s", w.Body)
	} else if strings.Contains(w.Body.String(), `"qname":"Limit"`) {
		t.Fatalf("the most called list is padded with what nothing calls: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/code/find?project="+q+"&q=help", ""); !strings.Contains(w.Body.String(), `"qname":"helper"`) {
		t.Fatalf("find: %s", w.Body)
	}
	// each kind chip lists its own kind, called or not
	for kind, want := range map[string]string{"const": `"qname":"Limit"`, "types": `"qname":"Box"`, "function": `"qname":"helper"`} {
		w := do(t, h, "GET", "/api/v1/code/find?project="+q+"&kind="+kind, "")
		if !strings.Contains(w.Body.String(), want) || kind != "types" && strings.Contains(w.Body.String(), `"qname":"Box"`) {
			t.Fatalf("kind %s: %s", kind, w.Body)
		}
	}
	w = do(t, h, "GET", "/api/v1/code/symbol?project="+q+"&path=store/store.go&qname=Open&line=4", "")
	var sym struct {
		Symbol  struct{ Doc string }
		Callers []struct {
			Path, In, Certainty string
			Line                int
		}
		CallersTotal int `json:"callers_total"`
		CallersFrom  int `json:"callers_from"` // main calls it twice: one caller
		Calls        []struct{ Target struct{ Qname string } }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sym); err != nil || sym.Symbol.Doc != "Open opens it." || sym.CallersTotal != 2 || sym.CallersFrom != 1 ||
		sym.Callers[0].In != "main" || len(sym.Calls) != 1 || sym.Calls[0].Target.Qname != "helper" {
		t.Fatalf("symbol: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/code/symbol?project="+q+"&path=store/store.go&qname=Gone", ""); w.Code != 404 {
		t.Fatalf("a definition not there: %d", w.Code)
	}

	// Made private: no answers, and its code map goes.
	settings.Save(s.Dir(), settings.Settings{Ignored: []string{root}})
	if w := do(t, h, "GET", "/api/v1/code/find?project="+q+"&q=help", ""); !strings.Contains(w.Body.String(), `"private":true`) {
		t.Fatalf("private: %s", w.Body)
	}
	settings.Save(s.Dir(), settings.Settings{})
	if w := do(t, h, "GET", "/api/v1/code/status?project="+q, ""); !strings.Contains(w.Body.String(), `"state":""`) {
		t.Fatalf("its code map is still there: %s", w.Body)
	}

	// A leftoff server holds no code.
	sh, _ := newServerMode(t)
	if w := do(t, sh, "GET", "/api/v1/code/status?project="+q, ""); w.Code == 200 {
		t.Fatalf("a server answered code questions: %d %s", w.Code, w.Body)
	}
}
