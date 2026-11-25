//go:build windows

package adapter

import (
	"reflect"
	"testing"
)

// Windows paths in patches, absolute and relative to the working folder.
func TestPatchFilesWindowsPaths(t *testing.T) {
	patch := "*** Begin Patch\n*** Update File: C:\\w\\proj\\a.txt\n@@\n+x\n*** Add File: docs\\new.md\n+hi\n*** End Patch\n"
	got := PatchFiles(patch, `C:\w\proj`)
	want := []string{`C:\w\proj\a.txt`, `C:\w\proj\docs\new.md`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
