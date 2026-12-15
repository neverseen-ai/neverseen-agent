package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neverseen-ai/neverseen-agent/internal/update"
)

// applies answers Apply from a list, one entry per call, then with nothing.
type applies struct {
	calls   atomic.Int64
	answers []func() (string, error)
}

func (a *applies) Apply(context.Context) (string, error) {
	n := int(a.calls.Add(1)) - 1
	if n < len(a.answers) {
		return a.answers[n]()
	}
	return "", nil
}

var quickPace = updatePace{first: time.Millisecond, every: time.Millisecond, idle: time.Millisecond}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A restart cuts whatever is streaming, so an installed release waits for it.
func TestAnInstalledReleaseWaitsForRequestsInFlight(t *testing.T) {
	u := &applies{answers: []func() (string, error){
		func() (string, error) { return "v0.4.0", nil },
	}}
	var busy atomic.Bool
	busy.Store(true)
	installed := make(chan string, 1)
	go watchForUpdate(t.Context(), discard(), u, busy.Load, quickPace, installed)

	select {
	case tag := <-installed:
		t.Fatalf("restart asked for %s with a request in flight", tag)
	case <-time.After(50 * time.Millisecond):
	}

	busy.Store(false)
	select {
	case tag := <-installed:
		if tag != "v0.4.0" {
			t.Errorf("restart asked for %q", tag)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no restart once the agent was idle")
	}
	if n := u.calls.Load(); n != 1 {
		t.Errorf("Apply was called %d times; the release was already installed after one", n)
	}
}

// A failed attempt is a line in the log and another attempt, never the end of
// updates for as long as the process lives — and never a restart.
func TestAFailedUpdateIsTriedAgain(t *testing.T) {
	u := &applies{answers: []func() (string, error){
		func() (string, error) { return "", errors.New("github is unreachable") },
		func() (string, error) { return "", update.ErrUnsigned },
		func() (string, error) { return "", nil },
		func() (string, error) { return "v0.4.0", nil },
	}}
	installed := make(chan string, 1)
	go watchForUpdate(t.Context(), discard(), u, func() bool { return false }, quickPace, installed)

	select {
	case tag := <-installed:
		if tag != "v0.4.0" || u.calls.Load() != 4 {
			t.Errorf("restart asked for %q after %d attempts; want v0.4.0 after 4", tag, u.calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("gave up after %d attempts", u.calls.Load())
	}
}

// An icon that could not be replaced must not keep the new agent from starting.
func TestAnAgentUpdatedWithoutItsIconStillRestarts(t *testing.T) {
	u := &applies{answers: []func() (string, error){
		func() (string, error) { return "v0.4.0", errors.New("the agent was updated and the icon was not") },
	}}
	installed := make(chan string, 1)
	go watchForUpdate(t.Context(), discard(), u, func() bool { return false }, quickPace, installed)

	select {
	case <-installed:
	case <-time.After(5 * time.Second):
		t.Fatal("no restart")
	}
}

func TestABuildFromACheckoutStopsAsking(t *testing.T) {
	u := &applies{answers: []func() (string, error){
		func() (string, error) { return "", update.ErrNotARelease },
	}}
	done := make(chan struct{})
	go func() {
		watchForUpdate(t.Context(), discard(), u, func() bool { return false }, quickPace, make(chan string, 1))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still asking")
	}
	if n := u.calls.Load(); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

// The command, on a build from a checkout — which is what a test binary is.
func TestUpdateRefusesABuildThatIsNotARelease(t *testing.T) {
	if err := run([]string{"update"}, nil, io.Discard); !errors.Is(err, update.ErrNotARelease) {
		t.Fatalf("update = %v; want ErrNotARelease", err)
	}
}
