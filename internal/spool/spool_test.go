package spool

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
)

func ev(text string) event.Event {
	return event.Event{Tool: "t", Session: "s", Project: "/p", Kind: event.UserPrompt, At: time.Now().UTC(), Text: text}
}

func TestAppendClaimReadDone(t *testing.T) {
	ctx := context.Background()
	sp, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.Append(ctx, ev("one"), ev("two")); err != nil {
		t.Fatal(err)
	}
	batches, err := sp.Claim(ctx)
	if err != nil || len(batches) != 1 {
		t.Fatalf("claim: %v %v", batches, err)
	}
	// Appends after a claim go to a new active file.
	sp.Append(ctx, ev("three"))
	evs, skipped, err := batches[0].Read()
	if err != nil || skipped != 0 || len(evs) != 2 || evs[1].Text != "two" || evs[0].V != event.Version {
		t.Fatalf("read: %+v skipped=%d err=%v", evs, skipped, err)
	}
	if err := sp.Done(batches[0]); err != nil {
		t.Fatal(err)
	}
	batches, _ = sp.Claim(ctx)
	if len(batches) != 1 {
		t.Fatalf("second claim: %d batches", len(batches))
	}
	// Nothing new: nothing to claim beyond pending.
	sp.Done(batches[0])
	if b, _ := sp.Claim(ctx); len(b) != 0 {
		t.Fatalf("empty claim returned %d", len(b))
	}
}

func TestConcurrentAppendsAllArrive(t *testing.T) {
	ctx := context.Background()
	sp, _ := Open(t.TempDir())
	const writers, each = 8, 50
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := sp.Append(ctx, ev("x")); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	batches, _ := sp.Claim(ctx)
	evs, skipped, _ := batches[0].Read()
	if len(evs) != writers*each || skipped != 0 {
		t.Fatalf("got %d events, %d skipped", len(evs), skipped)
	}
}

func TestTornLineIsSkipped(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	sp, _ := Open(data)
	sp.Append(ctx, ev("whole"))
	f, _ := os.OpenFile(filepath.Join(data, DirName, activeName), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"v":1,"kind":"user_prompt","text":"cut off by a power`)
	f.Close()
	batches, _ := sp.Claim(ctx)
	evs, skipped, err := batches[0].Read()
	if err != nil || len(evs) != 1 || skipped != 1 {
		t.Fatalf("evs=%d skipped=%d err=%v", len(evs), skipped, err)
	}
}

func TestRequeueAndPrune(t *testing.T) {
	ctx := context.Background()
	sp, _ := Open(t.TempDir())
	sp.Append(ctx, ev("a"))
	b1, _ := sp.Claim(ctx)
	sp.Done(b1[0])
	time.Sleep(time.Millisecond)
	sp.Append(ctx, ev("b"))
	b2, _ := sp.Claim(ctx)
	sp.Done(b2[0])

	// The database only knows the first batch (as after restoring an old snapshot).
	n, err := sp.Requeue(func(name string) (bool, error) { return name == b1[0].Name, nil })
	if err != nil || n != 1 {
		t.Fatalf("requeue n=%d err=%v", n, err)
	}
	pending, _ := sp.Claim(ctx)
	if len(pending) != 1 || pending[0].Name != b2[0].Name {
		t.Fatalf("pending after requeue: %+v", pending)
	}
	sp.PruneDone(0) // everything in done/ is older than "now"
	done, _ := sp.list(doneDir)
	if len(done) != 0 {
		t.Fatalf("prune left %d", len(done))
	}
}

func TestEnforceCap(t *testing.T) {
	ctx := context.Background()
	sp, _ := Open(t.TempDir())
	for i := 0; i < 3; i++ {
		sp.Append(ctx, ev("some text to take space"))
		sp.Claim(ctx)
		time.Sleep(time.Millisecond)
	}
	dropped, err := sp.EnforceCap(1) // tiny cap: drop all but nothing active
	if err != nil || len(dropped) != 3 {
		t.Fatalf("dropped %v err %v", dropped, err)
	}
}

func TestOversizeLineRejected(t *testing.T) {
	sp, _ := Open(t.TempDir())
	big := make([]byte, MaxLineBytes+1)
	for i := range big {
		big[i] = 'a'
	}
	if err := sp.Append(context.Background(), ev(string(big))); err == nil {
		t.Fatal("oversize line accepted")
	}
}

func TestEmpty(t *testing.T) {
	sp, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty := func() bool {
		ok, err := sp.Empty()
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !empty() {
		t.Fatal("a new spool is empty")
	}
	if err := sp.Append(ctx, event.Event{V: 1, Tool: "t", Session: "s", Project: "/p", Kind: event.UserPrompt}); err != nil {
		t.Fatal(err)
	}
	if empty() {
		t.Fatal("a new event waits")
	}
	batches, err := sp.Claim(ctx)
	if err != nil || len(batches) != 1 {
		t.Fatalf("claim %v %v", batches, err)
	}
	if empty() {
		t.Fatal("a pending batch waits")
	}
	if err := sp.Done(batches[0]); err != nil {
		t.Fatal(err)
	}
	if !empty() {
		t.Fatal("nothing waits once the batch is done")
	}
}
