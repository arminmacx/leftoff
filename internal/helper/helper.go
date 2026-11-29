// Package helper finds or starts the background leftoff service.
package helper

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/arminmacx/leftoff/internal/client"
)

// Timings.
const (
	DialTimeout = 100 * time.Millisecond // a local helper answers far faster
	PollEvery   = 50 * time.Millisecond
	// StartAgainEvery: while Ensure waits and nothing listens, it starts
	// the helper again this often. A helper started while the previous one
	// was still shutting down may have given up on the data folder.
	StartAgainEvery = time.Second
)

// EnvAddr overrides the helper address.
const EnvAddr = "LEFTOFF_ADDR"

// DefaultAddr is where the helper listens (SPEC.md §17).
const DefaultAddr = "127.0.0.1:47474"

// Addr returns the helper address.
func Addr() string {
	if a := os.Getenv(EnvAddr); a != "" {
		return a
	}
	return DefaultAddr
}

// Listening reports whether something accepts connections at addr.
func Listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, DialTimeout)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Start launches "leftoff serve" detached from the caller, logging to
// <dataDir>/logs/leftoff.log. A second copy exits on its own because the
// data folder is locked. It keeps running unless the settings give it an
// idle time; then the next Ensure starts it again.
func Start(dataDir, addr string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return StartProgram(exe, dataDir, addr)
}

// StartProgram is Start with the leftoff program to run (an update starts
// the new one).
func StartProgram(exe, dataDir, addr string) error {
	logs := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return err
	}
	cmd := exec.Command(exe, "-data-dir", dataDir, "serve", "-addr", addr,
		"-log-file", filepath.Join(logs, "leftoff.log"), "-quiet-if-running", "-exit-when-idle")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// Ensure starts the helper if nothing is listening. With wait > 0 it also
// waits until the helper answers or wait runs out.
func Ensure(ctx context.Context, dataDir, addr string, wait time.Duration) error {
	if Listening(addr) {
		return nil
	}
	if err := Start(dataDir, addr); err != nil {
		return err
	}
	if wait <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	c := client.New(addr, wait)
	started := time.Now()
	for {
		if c.Health(ctx) == nil {
			return nil
		}
		if time.Since(started) >= StartAgainEvery && !Listening(addr) {
			if err := Start(dataDir, addr); err != nil {
				return err
			}
			started = time.Now()
		}
		select {
		case <-ctx.Done():
			return errors.New("leftoff helper did not start in time")
		case <-time.After(PollEvery):
		}
	}
}
