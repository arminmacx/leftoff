package tlscert

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Preface is the line a paired computer sends before the TLS handshake.
// Antivirus HTTPS scanning (Avast's Web Shield, seen 2026-11-28) recognises
// TLS by a connection's first bytes and opens it with its own copy of the
// certificate, which the pin refuses; a connection that starts with this
// line doesn't look like TLS to it. The TLS inside, and the pin, are
// unchanged. The server accepts connections with and without it (browsers
// and older leftoff versions send none).
const Preface = "LEFTOFF/1\r\n"

// tlsHandshakeByte starts every TLS connection (a handshake record).
const tlsHandshakeByte = 0x16

// AcceptPreface returns a listener whose connections have the preface, if
// they start with it, taken off before TLS reads them. The check happens on
// a connection's first read (in its own goroutine), so a slow client never
// holds up Accept.
func AcceptPreface(ln net.Listener) net.Listener { return prefaceListener{ln} }

type prefaceListener struct{ net.Listener }

func (l prefaceListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &prefaceConn{Conn: c, r: bufio.NewReaderSize(c, len(Preface))}, nil
}

type prefaceConn struct {
	net.Conn
	r    *bufio.Reader
	once sync.Once
	err  error
}

func (c *prefaceConn) Read(p []byte) (int, error) {
	c.once.Do(func() {
		first, err := c.r.Peek(1)
		if err != nil || first[0] != Preface[0] {
			return // plain TLS (or anything else): read as it comes
		}
		head, err := c.r.Peek(len(Preface))
		if err == nil && string(head) == Preface {
			_, c.err = c.r.Discard(len(Preface))
		}
	})
	if c.err != nil {
		return 0, c.err
	}
	return c.r.Read(p)
}

// After PrefaceRefusals connections in a row that the server closed right
// after the preface (what an older leftoff does), connections go without
// it for PrefaceAgainAfter, then the preface is tried again (the server may
// have been updated). Two, so one network glitch doesn't switch it off.
const (
	PrefaceRefusals   = 2
	PrefaceAgainAfter = 10 * time.Minute
)

// PrefaceDialer opens pinned TLS connections that start with the preface.
// When the server doesn't take it (an older leftoff closes such a
// connection), it connects without it for PrefaceAgainAfter; a certificate
// other than the paired one is never a reason to change.
type PrefaceDialer struct {
	Fingerprint string
	Dial        time.Duration // connecting
	Handshake   time.Duration // the TLS handshake
	plainUntil  atomic.Int64  // Unix ns: no preface before this
	refusals    atomic.Int32  // connections in a row closed after the preface
	dials       atomic.Int32  // connections opened (tests)
}

// DialTLSContext is an http.Transport DialTLSContext.
func (d *PrefaceDialer) DialTLSContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if time.Now().UnixNano() >= d.plainUntil.Load() {
		conn, err := d.dial(ctx, network, addr, true)
		if err == nil {
			d.refusals.Store(0)
			return conn, nil
		}
		if !closedAfterPreface(ctx, err) {
			return nil, err
		}
		conn, plainErr := d.dial(ctx, network, addr, false)
		if plainErr != nil {
			return nil, errors.Join(err, plainErr)
		}
		if d.refusals.Add(1) >= PrefaceRefusals {
			d.refusals.Store(0)
			d.plainUntil.Store(time.Now().Add(PrefaceAgainAfter).UnixNano())
		}
		return conn, nil
	}
	return d.dial(ctx, network, addr, false)
}

// closedAfterPreface: the server closed or reset the connection during the
// handshake after the preface, which is what a server without it does. A
// timeout (a slow or stuck server), a refused certificate, a failed
// connect or the caller giving up are not.
func closedAfterPreface(ctx context.Context, err error) bool {
	var mismatch *MismatchError
	var dialErr *dialError
	var netErr net.Error
	if ctx.Err() != nil || errors.As(err, &mismatch) || errors.As(err, &dialErr) ||
		errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return false
	}
	var opErr *net.OpError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &opErr)
}

// dialError: connecting failed, before any preface or TLS.
type dialError struct{ err error }

func (e *dialError) Error() string { return e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

func (d *PrefaceDialer) dial(ctx context.Context, network, addr string, preface bool) (net.Conn, error) {
	d.dials.Add(1)
	raw, err := (&net.Dialer{Timeout: d.Dial}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, &dialError{err}
	}
	if preface {
		deadline := time.Now().Add(d.Handshake)
		if cd, ok := ctx.Deadline(); ok && cd.Before(deadline) {
			deadline = cd
		}
		raw.SetWriteDeadline(deadline)
		if _, err := raw.Write([]byte(Preface)); err != nil {
			raw.Close()
			return nil, err
		}
		raw.SetWriteDeadline(time.Time{})
	}
	conn := tls.Client(raw, Pinned(d.Fingerprint))
	hctx, cancel := context.WithTimeout(ctx, d.Handshake)
	defer cancel()
	if err := conn.HandshakeContext(hctx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}
