package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	if !CurrentStatus().Loaded {
		t.Fatal("not loaded after use")
	}
	state.Lock()
	state.lastUse = time.Now().Add(-2 * IdleUnload)
	state.Unlock()
	releaseIfIdle()
	if CurrentStatus().Loaded {
		t.Fatal("still loaded after the idle time")
	}
	if v, _ := Vector(context.Background(), "again"); v == nil || !CurrentStatus().Loaded {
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
		if _, err := load(modelFile, vocabFile); err != nil {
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

// useDir points the model at a fresh data folder and returns it.
func useDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	SetDataDir(d)
	state.Lock()
	state.m, state.loadErr = nil, nil
	state.Unlock()
	t.Cleanup(func() {
		state.Lock()
		modelDir, state.m, state.loadErr = "", nil, nil
		state.Unlock()
	})
	return Dir()
}

// breakSpare damages the spare copy inside the program until the test ends.
func breakSpare(t *testing.T) {
	t.Helper()
	state.Lock()
	old, oldOK := modelFile, spareOK
	modelFile = append([]byte{}, old[:len(old)-1]...)
	spareOK = func() bool { return false }
	state.m, state.loadErr = nil, nil
	state.Unlock()
	t.Cleanup(func() {
		state.Lock()
		modelFile, spareOK = old, oldOK
		state.Unlock()
	})
}

func TestModelFilesRepairThemselves(t *testing.T) {
	ctx := context.Background()
	dir := useDir(t)

	// First use: the files don't exist yet, so they are written from the spare.
	fc, err := Check()
	if err != nil || !fc.Repaired || !fc.SpareOK {
		t.Fatalf("first check: %+v %v", fc, err)
	}
	if _, err := os.Stat(filepath.Join(dir, modelFileName)); err != nil {
		t.Fatal("model file not written:", err)
	}
	if fc, _ := Check(); fc.Repaired {
		t.Fatal("an intact copy was rewritten")
	}

	// Damaged on disk: repaired on the next load, search keeps working.
	f, _ := os.OpenFile(filepath.Join(dir, modelFileName), os.O_WRONLY, 0)
	f.WriteAt([]byte("garbage"), 1000)
	f.Close()
	if v, err := Vector(ctx, "still works"); err != nil || v == nil {
		t.Fatalf("after damage: %v", err)
	}
	if CurrentStatus().Repaired.IsZero() {
		t.Fatal("repair not recorded")
	}

	// Deleted: Check puts it back.
	os.Remove(filepath.Join(dir, vocabFileName))
	if fc, err := Check(); err != nil || !fc.Repaired {
		t.Fatalf("after deleting: %+v %v", fc, err)
	}

	// Spare damaged but the data-folder copy intact: still works.
	breakSpare(t)
	if fc, err := Check(); err != nil || fc.SpareOK || fc.Repaired {
		t.Fatalf("damaged spare, good copy: %+v %v", fc, err)
	}
	if v, err := Vector(ctx, "works from the data folder"); err != nil || v == nil {
		t.Fatalf("damaged spare, good copy: %v", err)
	}

	// Both damaged: the one case that needs reinstalling leftoff; an error,
	// not a crash, and shown in the status.
	state.Lock()
	state.m = nil
	state.Unlock()
	os.Remove(filepath.Join(dir, modelFileName))
	_, err = Check()
	if err == nil || !strings.Contains(err.Error(), "reinstall leftoff") {
		t.Fatalf("both damaged: %v", err)
	}
	if st := CurrentStatus(); st.Err == nil || st.RetryAt.Before(time.Now()) {
		t.Fatalf("status: %+v", st)
	}
	if _, again := Vector(ctx, "x"); again == nil {
		t.Fatal("loaded with both copies damaged")
	}
}

func TestRepairForcesARewrite(t *testing.T) {
	dir := useDir(t)
	if _, err := Check(); err != nil {
		t.Fatal(err)
	}
	// Damage it in a way a later check would catch, then repair.
	path := filepath.Join(dir, modelFileName)
	f, _ := os.OpenFile(path, os.O_WRONLY, 0)
	f.WriteAt([]byte("garbage"), 1000)
	f.Close()
	fc, err := Repair()
	data, _ := os.ReadFile(path)
	vocab, _ := os.ReadFile(filepath.Join(dir, vocabFileName))
	if err != nil || !fc.Repaired || sumOf(data, string(vocab)) != expectedSum() {
		t.Fatalf("repair: %+v %v", fc, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(leftovers) > 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

func TestMalformedFilesAreAnErrorNotACrash(t *testing.T) {
	// A header that parses but tensors that run past the data.
	nl := bytes.IndexByte(modelFile, '\n')
	if _, err := load(modelFile[:nl+100], vocabFile); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("truncated model: %v", err)
	}
	if _, err := load([]byte("not a model"), vocabFile); err == nil {
		t.Fatal("garbage loaded")
	}
}

// BenchmarkLoadFromDataFolder: a load after an idle release (read and check
// the data-folder copy, expand the weights).
func BenchmarkLoadFromDataFolder(b *testing.B) {
	d := b.TempDir()
	SetDataDir(d)
	defer func() { state.Lock(); modelDir = ""; state.Unlock() }()
	if _, err := Check(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := safeLoad(Dir()); err != nil {
			b.Fatal(err)
		}
	}
}
