package store

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
)

const crashChildEnv = "LEFTOFF_CRASH_CHILD_DIR"

// TestCrashChild is the writer process killed by TestKilledWriterLosesNothing.
// It does nothing in a normal test run.
func TestCrashChild(t *testing.T) {
	dir := os.Getenv(crashChildEnv)
	if dir == "" {
		t.Skip("helper process only")
	}
	s, err := Open(context.Background(), Options{Dir: dir, Logger: quietLogger()})
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	out := bufio.NewWriter(os.Stdout)
	for i := 0; ; i++ {
		n, err := s.CreateNote(context.Background(), LocalUserID, NewNote{
			Project: "/p", Tool: "crash", Type: "note", Title: "note " + strconv.Itoa(i), Source: SourceExplicit,
		})
		if err != nil {
			fmt.Fprintln(out, "ERR", err)
			out.Flush()
			os.Exit(1)
		}
		// Only report a note after CreateNote returned, i.e. after commit.
		fmt.Fprintln(out, n.ID)
		out.Flush()
	}
}

// TestKilledWriterLosesNothing kills a process in the middle of a stream of
// writes, without any chance to clean up, then checks that the database is
// intact and every write that was confirmed is still there.
func TestKilledWriterLosesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses SIGKILL semantics")
	}
	const confirmedBeforeKill = 300
	dir := testDir(t)

	for round := 0; round < 3; round++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$")
		cmd.Env = append(os.Environ(), crashChildEnv+"="+dir)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var confirmed []int64
		sc := bufio.NewScanner(stdout)
		for sc.Scan() && len(confirmed) < confirmedBeforeKill {
			id, err := strconv.ParseInt(sc.Text(), 10, 64)
			if err != nil {
				cmd.Process.Kill()
				t.Fatalf("child said: %s", sc.Text())
			}
			confirmed = append(confirmed, id)
		}
		cmd.Process.Kill() // SIGKILL: no defer, no Close, no checkpoint
		cmd.Wait()
		if len(confirmed) < confirmedBeforeKill {
			t.Fatalf("round %d: child stopped early after %d writes", round, len(confirmed))
		}

		s := openTest(t, dir)
		if s.Recovery().Happened {
			t.Fatalf("round %d: a killed writer caused a repair: %+v", round, s.Recovery())
		}
		notes, err := s.GetNotes(context.Background(), LocalUserID, confirmed[len(confirmed)-MaxBatchIDs:], "")
		if err != nil {
			t.Fatal(err)
		}
		if len(notes) != MaxBatchIDs {
			t.Fatalf("round %d: %d of the last %d confirmed notes are missing", round, MaxBatchIDs-len(notes), MaxBatchIDs)
		}
		var total int
		s.db.QueryRow("SELECT count(*) FROM notes WHERE id IN (SELECT value FROM json_each(?))", jsonIDs(confirmed)).Scan(&total)
		if total != len(confirmed) {
			t.Fatalf("round %d: %d confirmed notes missing", round, len(confirmed)-total)
		}
		s.Close()
		if err := Check(context.Background(), dir); err != nil {
			t.Fatalf("round %d: database damaged after kill: %v", round, err)
		}
	}
}

func jsonIDs(ids []int64) string {
	b := []byte{'['}
	for i, id := range ids {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendInt(b, id, 10)
	}
	return string(append(b, ']'))
}
