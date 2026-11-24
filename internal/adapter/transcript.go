package adapter

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"strings"
)

// Limits for reading a tool's own session log (JSON lines).
const (
	// MaxTranscriptTail is how much of the log before the point where a
	// turn ended is read to find the agent's reply.
	MaxTranscriptTail = 1 << 20
	// MaxTranscriptLine: longer lines (big tool outputs) are skipped.
	MaxTranscriptLine = 1 << 20
	// transcriptReadBuffer is the read buffer; longer lines are read in parts.
	transcriptReadBuffer = 64 << 10
)

// LineKind is what a session-log line means for finding a turn's reply.
type LineKind int

// Line kinds.
const (
	OtherLine  LineKind = iota
	PromptLine          // the user started a turn
	ReplyLine           // the agent wrote text to the user
)

// TurnReply returns the agent's last non-empty text of the turn that ended
// when the log at path was size bytes long: reply lines after the last
// prompt before that point, up to the next prompt after it. classify reads
// one line; it is only called for lines containing one of the markers (a
// cheap filter, since most lines are other events).
func TurnReply(path string, size int64, markers [][]byte, classify func(line []byte) (LineKind, string)) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var offset int64
	if size > MaxTranscriptTail {
		offset = size - MaxTranscriptTail
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return ""
		}
	}
	reply := ""
	r := bufio.NewReaderSize(f, transcriptReadBuffer)
	for {
		b, n, readErr := NextLine(r, MaxTranscriptLine)
		at := offset
		offset += n
		if readErr != nil && len(b) == 0 {
			return reply
		}
		marked := false
		for _, m := range markers {
			if bytes.Contains(b, m) {
				marked = true
				break
			}
		}
		if !marked {
			continue
		}
		switch kind, text := classify(b); kind { // a line cut by the seek classifies as other
		case PromptLine:
			if at >= size {
				return reply // the next turn began
			}
			reply = "" // a later turn began before the end point
		case ReplyLine:
			if strings.TrimSpace(text) != "" {
				reply = text
			}
		}
	}
}

// NextLine reads one line without its newline. A line longer than max is
// consumed but returned as nil. n counts every byte read.
func NextLine(r *bufio.Reader, max int) (line []byte, n int64, err error) {
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		n += int64(len(chunk))
		if !tooLong {
			if len(line)+len(chunk) > max {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			return nil, n, err
		}
		return bytes.TrimSuffix(line, []byte("\n")), n, err
	}
}

// NewLineReader opens a buffered reader for a session log.
func NewLineReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, transcriptReadBuffer) }

// OpenNear opens a session log positioned MaxTranscriptTail bytes before
// size (the log's size when the hook ran), so entries written around that
// moment are read without reading the whole log.
func OpenNear(path string, size int64) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if size > MaxTranscriptTail {
		if _, err := f.Seek(size-MaxTranscriptTail, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}
