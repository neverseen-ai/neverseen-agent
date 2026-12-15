package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/neverseen-ai/neverseen-agent/internal/update"
)

// newUpdater describes this installation to internal/update: the running version,
// the platform, and where the running binary actually is.
func newUpdater() (*update.Updater, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find this binary: %w", err)
	}
	// Through any link, or the link is what gets replaced and the binary it named
	// stays as it was.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, fmt.Errorf("find this binary: %w", err)
	}
	return &update.Updater{
		Base:    update.DefaultBase,
		Keys:    update.ReleaseKeys(),
		Current: version,
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
		Binary:  exe,
	}, nil
}

// runUpdate installs the latest signed release now, which is what the agent does
// on its own unless NEVERSEEN_AUTO_UPDATE is off.
//
// It replaces the binaries and restarts nothing: a command typed in a terminal
// cannot tell whether a conversation is in flight through the agent, and the
// running agent can.
func runUpdate(stdout io.Writer) error {
	u, err := newUpdater()
	if err != nil {
		return err
	}
	tag, err := u.Apply(context.Background())
	if tag == "" {
		if err == nil {
			fmt.Fprintf(stdout, "%s is the latest release.\n", version)
		}
		return err
	}
	fmt.Fprintf(stdout, "Installed %s. The previous agent is kept as %s.old.\n", tag, u.Binary)
	fmt.Fprintln(stdout, "Run `neverseen service restart` for it to take over.")
	return err
}

// updatePace is when the agent asks for a release.
type updatePace struct {
	// first is how long after start-up the first question is asked: late enough
	// that an agent restarting in a loop asks nothing, early enough that a laptop
	// shut every evening still gets its answer.
	first time.Duration
	// every is the gap between two questions after that.
	every time.Duration
	// idle is how often a freshly updated agent looks for a moment with no request
	// in flight.
	idle time.Duration
}

var defaultUpdatePace = updatePace{first: 2 * time.Minute, every: 6 * time.Hour, idle: 5 * time.Second}

// applier is *update.Updater, as watchForUpdate sees it.
type applier interface {
	Apply(ctx context.Context) (string, error)
}

// watchForUpdate installs each new release, then reports its tag on installed once
// no request is in flight, and returns. The caller stops the agent on that; whatever
// supervises it starts the new binary.
//
// It waits for an idle moment because a restart cuts whatever is streaming: the
// turn is lost, and so is the mapping it was being restored from. It waits with no
// deadline — an agent that is never idle is one being used, and the update takes
// effect at the next start whatever happens here.
//
// Nothing here can stop the masking: every failure is a line in the log and another
// attempt later.
func watchForUpdate(ctx context.Context, logger *slog.Logger, u applier, busy func() bool, pace updatePace, installed chan<- string) {
	timer := time.NewTimer(pace.first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		tag, err := u.Apply(ctx)
		switch {
		case errors.Is(err, update.ErrNotARelease):
			logger.Info("not a release build, so it will not update itself", "version", version)
			return
		case errors.Is(err, update.ErrUnsigned):
			logger.Info("a newer release is published and not signed yet; asking again later", "detail", err.Error())
		case err != nil:
			logger.Warn("the update did not go through; asking again later", "error", err)
		}

		if tag != "" {
			logger.Info("a new release is installed; restarting once no request is in flight", "release", tag)
			for busy() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(pace.idle):
				}
			}
			installed <- tag
			return
		}
		timer.Reset(pace.every)
	}
}
