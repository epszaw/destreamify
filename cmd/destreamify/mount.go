package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"destreamify/internal/slskd"
)

// errStaleMount means slskd does not write into the local downloads directory,
// typically because data/ was deleted or moved while its container was running.
var errStaleMount = errors.New("slskd does not see the downloads directory")

const (
	composeFile         = "docker-compose.yml"
	defaultSlskdDownDir = "data/slskd/downloads"
)

// prepareSlskdDownloads creates the local slskd downloads directory if needed
// and checks that slskd writes into the same place: a probe file is created
// locally and must show up in slskd's own listing of its downloads directory.
func prepareSlskdDownloads(ctx context.Context, c *slskd.Client, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating slskd downloads dir: %w", err)
	}
	name := fmt.Sprintf(".destreamify-probe-%d", time.Now().UnixNano())
	probe := filepath.Join(dir, name)
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		return fmt.Errorf("slskd downloads dir %s is not writable: %w", dir, err)
	}
	defer os.Remove(probe)

	ctx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	names, err := c.DownloadsRootFiles(ctx)
	var apiErr *slskd.APIError
	switch {
	case slskd.IsNotFound(err):
		return nil // older slskd without the files API: cannot verify
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusInternalServerError:
		// slskd fails validating its own options when a configured directory
		// (downloads/incomplete) vanished from under it.
		return staleMountError(dir, err)
	case err != nil:
		return fmt.Errorf("listing slskd downloads dir: %w", err)
	}
	for _, n := range names {
		if strings.HasSuffix(strings.ReplaceAll(n, `\`, "/"), name) {
			return nil
		}
	}
	return staleMountError(dir, nil)
}

func staleMountError(dir string, cause error) error {
	abs, _ := filepath.Abs(dir)
	msg := fmt.Sprintf(`%v: %s
If slskd runs in docker compose and data/ was deleted or moved, recreate the container:
    docker compose up -d --force-recreate
Otherwise pass --slskd-downloads with the folder slskd downloads into.`, errStaleMount, abs)
	if cause != nil {
		msg += "\n(" + cause.Error() + ")"
	}
	return &staleErr{msg}
}

type staleErr struct{ msg string }

func (e *staleErr) Error() string   { return e.msg }
func (e *staleErr) Is(t error) bool { return t == errStaleMount }

// ensureSlskd makes slskd ready for a run: reachable, writing into dir and
// logged in to Soulseek. When slskd is the container from this project's
// docker-compose.yml and its mounts went stale (data/ removed), the container
// is recreated automatically.
func ensureSlskd(ctx context.Context, c *slskd.Client, slskdURL, dir string, logf func(string, ...any)) error {
	sctx, done := context.WithTimeout(ctx, 10*time.Second)
	_, err := c.Server(sctx)
	done()
	if err != nil {
		return fmt.Errorf("slskd at %s: %w (is docker compose up?)", slskdURL, err)
	}

	err = prepareSlskdDownloads(ctx, c, dir)
	if errors.Is(err, errStaleMount) && canRecreate(dir) {
		logf("slskd lost its data folders (was data/ removed?) — recreating the container…")
		cmd := exec.CommandContext(ctx, "docker", "compose", "up", "-d", "--force-recreate")
		if out, cerr := cmd.CombinedOutput(); cerr != nil {
			return fmt.Errorf("docker compose up --force-recreate: %v\n%s", cerr, out)
		}
		if werr := waitLoggedIn(ctx, c, 2*time.Minute, logf); werr != nil {
			return werr
		}
		err = prepareSlskdDownloads(ctx, c, dir)
	}
	if err != nil {
		return err
	}

	sctx, done = context.WithTimeout(ctx, 10*time.Second)
	srv, err := c.Server(sctx)
	done()
	if err != nil {
		return fmt.Errorf("slskd at %s: %w", slskdURL, err)
	}
	if !srv.IsLoggedIn {
		return fmt.Errorf("slskd is not logged in to Soulseek (state %q); check SLSK_USERNAME/SLSK_PASSWORD", srv.State)
	}
	return nil
}

// canRecreate reports whether slskd is (most likely) the container defined in
// this directory's docker-compose.yml, with the default downloads folder.
func canRecreate(dir string) bool {
	if filepath.Clean(dir) != filepath.Clean(defaultSlskdDownDir) {
		return false
	}
	if _, err := os.Stat(composeFile); err != nil {
		return false
	}
	_, err := exec.LookPath("docker")
	return err == nil
}

// waitLoggedIn polls slskd until it is up and logged in to Soulseek.
func waitLoggedIn(ctx context.Context, c *slskd.Client, timeout time.Duration, logf func(string, ...any)) error {
	deadline := time.Now().Add(timeout)
	state := "starting"
	for time.Now().Before(deadline) {
		sctx, done := context.WithTimeout(ctx, 5*time.Second)
		srv, err := c.Server(sctx)
		done()
		if err == nil {
			if srv.IsLoggedIn {
				logf("slskd is back and logged in")
				return nil
			}
			state = srv.State
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("slskd did not log in to Soulseek within %s (state %q)", timeout, state)
}
