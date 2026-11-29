package embed

import (
	"os"
	"testing"
	"unsafe"
)

// After its pages are dropped, the spare model reads back unchanged from
// the program file; plain memory is never dropped.
func TestDropPagesKeepsTheSpare(t *testing.T) {
	if !spareOK() { // hashes the spare, then drops its pages
		t.Fatal("spare damaged before the test")
	}
	if sumOf(modelFile, vocabFile) != expectedSum() {
		t.Fatal("the spare reads back changed after its pages were dropped")
	}
	heap := make([]byte, 4*os.Getpagesize())
	start := uintptr(unsafe.Pointer(unsafe.SliceData(heap)))
	if fromFile(start, start+uintptr(len(heap))) {
		t.Fatal("plain memory taken for a file")
	}
	page := uintptr(os.Getpagesize())
	m := uintptr(unsafe.Pointer(unsafe.SliceData(modelFile)))
	if !fromFile((m+page-1)&^(page-1), (m+uintptr(len(modelFile)))&^(page-1)) {
		t.Fatal("the spare isn't seen as read from the program file")
	}
}
