package embed

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// dropPages lets the system take back the memory pages that lie wholly
// inside b; if b is read again they come back from the program file. Only
// for data built into the program that is never written to: the spare
// model, which is hashed once at start and otherwise unused, kept 23 MB
// counted against an idle helper (measured 2026-11-29; SPEC.md §14).
//
// Only when the system's map shows those pages are read from a file: in a
// packed program they would be plain memory, and dropping them would leave
// zeros where the model was.
func dropPages(b []byte) {
	if len(b) == 0 {
		return
	}
	page := uintptr(os.Getpagesize())
	start := uintptr(unsafe.Pointer(unsafe.SliceData(b)))
	first := (start + page - 1) &^ (page - 1) // whole pages only: neighbours may be written to
	last := (start + uintptr(len(b))) &^ (page - 1)
	if last <= first || !fromFile(first, last) {
		return
	}
	_ = unix.Madvise(b[first-start:last-start], unix.MADV_DONTNEED) // a hint: nothing to do if refused
}

// fromFile reports whether every page from first to last is mapped from a
// file, per /proc/self/maps ("start-end perms offset dev inode path").
func fromFile(first, last uintptr) bool {
	f, err := os.Open("/proc/self/maps")
	if err != nil {
		return false
	}
	defer f.Close()
	covered := first
	sc := bufio.NewScanner(f)
	for sc.Scan() && covered < last {
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue // no path: plain memory
		}
		lo, hi, ok := strings.Cut(fields[0], "-")
		from, err1 := strconv.ParseUint(lo, 16, 64)
		to, err2 := strconv.ParseUint(hi, 16, 64)
		if !ok || err1 != nil || err2 != nil || uintptr(from) > covered || uintptr(to) <= covered {
			continue
		}
		if fields[4] == "0" || strings.HasPrefix(fields[5], "[") { // not a file
			return false
		}
		covered = uintptr(to)
	}
	return covered >= last
}
