package tlscert

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func testCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	cert, _, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return cert, Fingerprint(cert.Certificate[0])
}

// serve answers "ok" on each TLS connection; acceptPreface as the server
// does since the preface, or not (an older leftoff). It counts connections.
func serve(t *testing.T, cert tls.Certificate, acceptPreface bool) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int32
	inner := ln
	if acceptPreface {
		inner = AcceptPreface(ln)
	}
	tl := tls.NewListener(inner, &tls.Config{Certificates: []tls.Certificate{cert}})
	go func() {
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			go func() {
				defer c.Close()
				if c.(*tls.Conn).Handshake() == nil {
					c.Write([]byte("ok"))
				}
			}()
		}
	}()
	return ln.Addr().String(), &n
}

func dialer(fp string) *PrefaceDialer {
	return &PrefaceDialer{Fingerprint: fp, Dial: time.Second, Handshake: 2 * time.Second}
}

func readOK(t *testing.T, c net.Conn, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	b, _ := io.ReadAll(c)
	if string(b) != "ok" {
		t.Fatalf("got %q", b)
	}
}

func TestPrefaceAndPlainBothAccepted(t *testing.T) {
	cert, fp := testCert(t)
	addr, _ := serve(t, cert, true)
	c, err := dialer(fp).DialTLSContext(context.Background(), "tcp", addr)
	readOK(t, c, err)
	// Browsers and older leftoff versions send no preface.
	c, err = tls.Dial("tcp", addr, Pinned(fp))
	readOK(t, c, err)
}

func TestOlderServerFallsBackWithoutPreface(t *testing.T) {
	cert, fp := testCert(t)
	addr, _ := serve(t, cert, false)
	d := dialer(fp)
	for i := 0; i < PrefaceRefusals; i++ { // each works, by trying without the preface
		c, err := d.DialTLSContext(context.Background(), "tcp", addr)
		readOK(t, c, err)
	}
	if until := time.Unix(0, d.plainUntil.Load()); time.Until(until) < PrefaceAgainAfter-time.Minute {
		t.Fatalf("plain until %v", until)
	}
	before := d.dials.Load()
	c, err := d.DialTLSContext(context.Background(), "tcp", addr)
	readOK(t, c, err)
	if got := d.dials.Load() - before; got != 1 {
		t.Fatalf("%d connections once switched: the preface was still tried", got)
	}
}

// A server that doesn't answer is a timeout, not a reason to try again
// without the preface (that would double the wait).
func TestSlowServerIsNotRetried(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // accepts and says nothing
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	d := &PrefaceDialer{Fingerprint: "x", Dial: time.Second, Handshake: 200 * time.Millisecond}
	if _, err := d.DialTLSContext(context.Background(), "tcp", ln.Addr().String()); err == nil {
		t.Fatal("no error from a silent server")
	}
	if got := d.dials.Load(); got != 1 {
		t.Fatalf("%d connections to a silent server", got)
	}
}

func TestOtherCertificateIsNotRetried(t *testing.T) {
	cert, _ := testCert(t)
	_, paired := testCert(t)
	addr, _ := serve(t, cert, true)
	d := dialer(paired)
	_, err := d.DialTLSContext(context.Background(), "tcp", addr)
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("want a mismatch, got %v", err)
	}
	if got := d.dials.Load(); got != 1 {
		t.Fatalf("%d connections: a refused certificate was tried again", got)
	}
}

// scanner stands in for antivirus HTTPS scanning: a connection that starts
// like TLS is opened with the scanner's own certificate; anything else is
// passed through to the server untouched.
func scanner(t *testing.T, upstream string) string {
	t.Helper()
	own, _ := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				first, err := r.Peek(1)
				if err != nil {
					return
				}
				if first[0] == tlsHandshakeByte {
					tls.Server(&readerConn{c, r}, &tls.Config{Certificates: []tls.Certificate{own}}).Handshake()
					return
				}
				up, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(up, r)
				io.Copy(c, up)
			}()
		}
	}()
	return ln.Addr().String()
}

type readerConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *readerConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func TestScannerDoesNotOpenAPrefacedConnection(t *testing.T) {
	cert, fp := testCert(t)
	addr, _ := serve(t, cert, true)
	via := scanner(t, addr)
	c, err := dialer(fp).DialTLSContext(context.Background(), "tcp", via)
	readOK(t, c, err) // the real server, pin intact
	// Without the preface the scanner opens it, and the pin refuses.
	_, err = tls.Dial("tcp", via, Pinned(fp))
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("plain TLS through the scanner: %v", err)
	}
}
