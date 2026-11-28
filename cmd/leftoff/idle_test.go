package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestActivityCountsConnectionsAndRequests(t *testing.T) {
	a := newActivity()
	a.last.Store(time.Now().Add(-time.Hour).UnixNano())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	counted := a.listener(ln)
	go func() {
		if c, err := counted.Accept(); err == nil {
			c.Close()
		}
	}()
	c, err := net.Dial("tcp", ln.Addr().String()) // what a hook does to check the helper
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	for i := 0; i < 100 && a.idleFor() > time.Minute; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if a.idleFor() > time.Minute {
		t.Fatal("a connection did not count as use")
	}

	a.last.Store(time.Now().Add(-time.Hour).UnixNano())
	a.handler(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/health", nil))
	if a.idleFor() > time.Minute {
		t.Fatal("a request did not count as use")
	}
}
