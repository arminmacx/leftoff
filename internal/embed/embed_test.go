package embed

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// reference.json holds, for awkward texts, the token IDs and vectors of a
// plain numpy forward pass over the original float32 all-MiniLM-L6-v2
// weights (tokenizers 0.23.3), which matched fastembed's ONNX output to
// 1.000000 cosine on every case.
type refCase struct {
	Text   string    `json:"text"`
	IDs    []int32   `json:"ids"`
	Vector []float32 `json:"vector"`
}

// MinReferenceCosine: vectors from the 8-bit weights stay this close to the
// float32 reference.
const MinReferenceCosine = 0.99

func TestMatchesReference(t *testing.T) {
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []refCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	m, err := acquire()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := m.tokens(c.Text); !reflect.DeepEqual(got, c.IDs) {
			t.Errorf("%.40q: token IDs\n got %v\nwant %v", c.Text, got, c.IDs)
			continue
		}
		v, err := Vector(context.Background(), c.Text)
		if err != nil {
			t.Fatal(err)
		}
		cos := Cosine(v, c.Vector)
		t.Logf("%.6f %.40q", cos, c.Text)
		if cos < MinReferenceCosine {
			t.Errorf("%.40q: cosine to the reference %.5f", c.Text, cos)
		}
	}
}

func TestReleasedWhenIdle(t *testing.T) {
	Vector(context.Background(), "warm up")
	if !Loaded() {
		t.Fatal("not loaded after use")
	}
	state.Lock()
	state.lastUse = time.Now().Add(-2 * IdleUnload)
	state.Unlock()
	releaseIfIdle()
	if Loaded() {
		t.Fatal("still loaded after the idle time")
	}
	if v, _ := Vector(context.Background(), "again"); v == nil || !Loaded() {
		t.Fatal("not reloaded on the next use")
	}
}

func BenchmarkShortQuery(b *testing.B) {
	ctx := context.Background()
	Vector(ctx, "x")
	for i := 0; i < b.N; i++ {
		Vector(ctx, "why did the graph page break in my browser")
	}
}

func BenchmarkLongNote(b *testing.B) {
	text := ""
	for len(text) < 1200 {
		text += "Added a token-bucket limiter in api/limit.go; one test still fails on the 429 status. "
	}
	ctx := context.Background()
	Vector(ctx, "x")
	for i := 0; i < b.N; i++ {
		Vector(ctx, text)
	}
}

func BenchmarkLoad(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, err := load(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := Vector(ctx, "a search the user already replaced"); err == nil || v != nil {
		t.Fatalf("got %v, %v; want the context's error", v, err)
	}
	if v, err := Vector(context.Background(), "!!! ???"); err != nil || v == nil {
		t.Fatalf("punctuation still has word pieces: %v %v", v, err)
	}
}
