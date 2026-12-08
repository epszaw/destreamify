package soulseek

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"destreamify/internal/library"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/source"
	"destreamify/internal/tracks"
)

// DownloadConfig tunes the download phase.
type DownloadConfig struct {
	DownloadsDir string        // slskd downloads directory as seen from this machine
	QueueTimeout time.Duration // give up on a peer whose queue does not move
	StallTimeout time.Duration // give up on a transfer that stops progressing
	PollInterval time.Duration
	PerPeer      int           // max simultaneous transfers from one peer (default 1)
	PeerCooldown time.Duration // skip a peer this long after it was overwhelmed/unreachable
	LocateWait   time.Duration // how long to wait for slskd to move a finished file (default 30s)
}

// Downloader fetches candidates through slskd and moves them into the library.
// It is safe for concurrent use; per-peer limits are shared across goroutines.
type Downloader struct {
	Client  *slskd.Client
	Library *library.Library // where finished files are moved
	Config  DownloadConfig
	// Logf receives progress lines; may be nil.
	Logf func(format string, args ...any)

	mu       sync.Mutex
	active   map[string]int       // username -> transfers in flight
	cooldown map[string]time.Time // username -> skip until
	waiting  map[*skipper]bool    // fetches that SkipQueued can abort
}

// skipper lets SkipQueued abort one fetch while it waits in a peer's queue.
type skipper struct {
	key    string        // tracks.Track.Key of the download
	ch     chan struct{} // closed to skip
	queued bool          // waiting in the peer's queue (guarded by Downloader.mu)
}

func (d *Downloader) watchSkip(key string) (*skipper, func()) {
	sk := &skipper{key: key, ch: make(chan struct{})}
	d.mu.Lock()
	if d.waiting == nil {
		d.waiting = map[*skipper]bool{}
	}
	d.waiting[sk] = true
	d.mu.Unlock()
	return sk, func() {
		d.mu.Lock()
		delete(d.waiting, sk)
		d.mu.Unlock()
	}
}

func (d *Downloader) setQueued(sk *skipper, queued bool) {
	d.mu.Lock()
	sk.queued = queued
	d.mu.Unlock()
}

// SkipQueued makes every download that is waiting in a peer's queue, with no
// bytes received yet, give up on that peer and move on to its next candidate,
// as when --queue-timeout runs out. With keys (tracks.Track.Key), only those
// tracks are skipped. It returns how many downloads were skipped.
func (d *Downloader) SkipQueued(keys ...string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for sk := range d.waiting {
		if sk.queued && (len(keys) == 0 || slices.Contains(keys, sk.key)) {
			close(sk.ch)
			delete(d.waiting, sk)
			n++
		}
	}
	return n
}

func (d *Downloader) logf(format string, args ...any) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}

// tryAcquire reserves a transfer slot for a peer unless it is busy or cooling
// down. A file of an album folder is already queued at the peer with the rest
// of the folder, so watching it does not count against --per-peer.
func (d *Downloader) tryAcquire(user string, albumFile bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		d.active, d.cooldown = map[string]int{}, map[string]time.Time{}
	}
	if time.Now().Before(d.cooldown[user]) || (!albumFile && d.active[user] >= max(d.Config.PerPeer, 1)) {
		return false
	}
	d.active[user]++
	return true
}

func (d *Downloader) release(user string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active[user]--
	if err != nil && peerUnavailable(err) && d.Config.PeerCooldown > 0 {
		d.cooldown[user] = time.Now().Add(d.Config.PeerCooldown)
	}
}

func (d *Downloader) coolingDown(user string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Before(d.cooldown[user])
}

// peerUnavailable reports errors that concern the peer rather than one file:
// it is overloaded, its queue limits are hit, or it cannot be reached.
func peerUnavailable(err error) bool {
	s := strings.ToLower(err.Error())
	for _, k := range []string{"overwhelmed", "too many", "failed to connect", "offline", "banned"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// Download tries candidates in rank order until one succeeds, skipping peers
// that are busy with another track or cooling down. It returns the library path
// and the candidates with failure reasons filled in. report (may be nil)
// receives progress updates.
func (d *Downloader) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(source.Progress)) (string, []results.Candidate, error) {
	if report == nil {
		report = func(source.Progress) {}
	}
	cands = append([]results.Candidate(nil), cands...)
	attempts := 0
	for {
		idx, remaining, waitable := -1, 0, false
		for i := range cands {
			if cands[i].Failed != "" {
				continue
			}
			remaining++
			if d.tryAcquire(cands[i].Username, cands[i].AlbumFile) {
				idx = i
				break
			}
			if !d.coolingDown(cands[i].Username) {
				waitable = true // busy with another track; a slot will free up
			}
		}
		if remaining == 0 {
			return "", cands, errors.New("all candidates failed")
		}
		if idx < 0 {
			if !waitable {
				return "", cands, errors.New("all remaining peers are unavailable; run again later")
			}
			report(source.Progress{Stage: source.StageWaitPeer, Attempt: attempts, Candidates: len(cands)})
			select {
			case <-ctx.Done():
				return "", cands, ctx.Err()
			case <-time.After(time.Second):
			}
			continue
		}

		c := &cands[idx]
		attempts++
		base := source.Progress{Peer: c.Username, Attempt: attempts, Candidates: len(cands), Size: c.Size}
		rep := func(s source.Stage, place int, done int64, giveUp time.Time) {
			p := base
			p.Stage, p.QueuePlace, p.Transferred, p.GiveUpAt = s, place, done, giveUp
			report(p)
		}
		rep(source.StageConnecting, 0, 0, time.Time{})
		local, err := d.fetch(ctx, t.Key(), c, rep)
		d.release(c.Username, err)
		if err != nil && errors.Is(context.Cause(ctx), source.ErrPaused) {
			d.abandon(c)
			return "", cands, ctx.Err()
		}
		if err == nil {
			rep(source.StageImporting, 0, c.Size, time.Time{})
			dest, err := d.importFile(t, local, c)
			if err != nil {
				return "", cands, err
			}
			return dest, cands, nil
		}
		if ctx.Err() != nil {
			return "", cands, ctx.Err()
		}
		c.Failed = err.Error()
		d.logf("  ✗ %s from %s: %v", path.Base(slash(c.Filename)), c.Username, err)
	}
}

var (
	errQueueTimeout = errors.New("queued too long")
	errStalled      = errors.New("transfer stalled")
	errVanished     = errors.New("transfer disappeared from slskd")
	errSkipped      = errors.New("skipped while queued")
)

func (d *Downloader) fetch(ctx context.Context, key string, c *results.Candidate, rep func(source.Stage, int, int64, time.Time)) (string, error) {
	// Leftovers from earlier runs: reuse a success, clear failures, follow active ones.
	active := false
	existing, err := d.Client.UserDownloads(ctx, c.Username)
	if err != nil {
		return "", err
	}
	for _, t := range existing {
		if t.Filename != c.Filename {
			continue
		}
		switch {
		case t.Succeeded():
			if p, err := d.locate(c); err == nil {
				return p, nil
			}
			_ = d.Client.CancelDownload(ctx, c.Username, t.ID, true)
		case t.Completed():
			_ = d.Client.CancelDownload(ctx, c.Username, t.ID, true)
		default:
			active = true
		}
	}

	if !active {
		if err := d.Client.Enqueue(ctx, c.Username, slskd.EnqueueFile{Filename: c.Filename, Size: c.Size}); err != nil {
			return "", err
		}
	}

	start := time.Now()
	lastProgress := time.Now()
	lastBytes := int64(-1)
	ticker := time.NewTicker(d.Config.PollInterval)
	defer ticker.Stop()
	sk, unwatch := d.watchSkip(key)
	defer unwatch()
	transferID := ""

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-sk.ch:
			if transferID != "" {
				d.cancel(c.Username, transferID)
			}
			return "", errSkipped
		case <-ticker.C:
		}
		now := time.Now()
		ts, err := d.Client.UserDownloads(ctx, c.Username)
		if err != nil {
			if now.Sub(start) > d.Config.QueueTimeout {
				return "", err
			}
			continue
		}
		var t *slskd.Transfer
		for i := range ts {
			if ts[i].Filename == c.Filename {
				t = &ts[i]
			}
		}
		if t == nil {
			if now.Sub(start) > time.Minute {
				return "", errVanished
			}
			continue
		}
		transferID = t.ID
		queued := !t.Completed() && !t.InProgress()
		d.setQueued(sk, queued)

		switch {
		case t.Succeeded():
			return d.waitLocate(ctx, c)
		case t.Completed():
			d.remove(c.Username, t.ID)
			reason := t.State
			if t.Exception != "" {
				reason += ": " + t.Exception
			}
			return "", errors.New(reason)
		case t.InProgress():
			rep(source.StageTransferring, 0, t.BytesTransferred, time.Time{})
			if t.BytesTransferred != lastBytes {
				lastBytes, lastProgress = t.BytesTransferred, now
			} else if now.Sub(lastProgress) > d.Config.StallTimeout {
				d.cancel(c.Username, t.ID)
				return "", errStalled
			}
		default: // Requested, Queued, Initializing
			rep(source.StageQueued, t.PlaceInQueue, 0, start.Add(d.Config.QueueTimeout))
			lastProgress = now
			if now.Sub(start) > d.Config.QueueTimeout {
				d.cancel(c.Username, t.ID)
				return "", errQueueTimeout
			}
		}
	}
}

func (d *Downloader) cancel(username, id string) {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_ = d.Client.CancelDownload(ctx, username, id, false)
	time.Sleep(time.Second)
	_ = d.Client.CancelDownload(ctx, username, id, true)
}

// abandon cancels and removes the unfinished transfers of c in slskd.
func (d *Downloader) abandon(c *results.Candidate) {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	ts, err := d.Client.UserDownloads(ctx, c.Username)
	done()
	if err != nil {
		d.logf("  pause: cannot list transfers of %s: %v", c.Username, err)
		return
	}
	for _, t := range ts {
		if t.Filename == c.Filename && !t.Completed() {
			d.cancel(c.Username, t.ID)
		}
	}
}

func (d *Downloader) remove(username, id string) {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_ = d.Client.CancelDownload(ctx, username, id, true)
}

func slash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

// waitLocate retries locate: slskd marks a transfer Succeeded slightly before
// it moves the file from the incomplete to the downloads directory.
func (d *Downloader) waitLocate(ctx context.Context, c *results.Candidate) (string, error) {
	wait := d.Config.LocateWait
	if wait <= 0 {
		wait = 30 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		p, err := d.locate(c)
		if err == nil || time.Now().After(deadline) {
			return p, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// locate finds the finished file in the slskd downloads directory. slskd saves
// to <downloads>/<remote parent dir>/<file>, but may rename on collisions, so
// fall back to scanning for a file of the same size and extension.
func (d *Downloader) locate(c *results.Candidate) (string, error) {
	remote := slash(c.Filename)
	base := path.Base(remote)
	parent := path.Base(path.Dir(remote))
	for _, p := range []string{
		filepath.Join(d.Config.DownloadsDir, parent, base),
		filepath.Join(d.Config.DownloadsDir, base),
	} {
		if st, err := os.Stat(p); err == nil && st.Size() == c.Size {
			return p, nil
		}
	}

	var best string
	var bestTime time.Time
	ext := strings.ToLower(filepath.Ext(base))
	_ = filepath.WalkDir(d.Config.DownloadsDir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || strings.ToLower(filepath.Ext(p)) != ext {
			return nil
		}
		info, err := e.Info()
		if err != nil || info.Size() != c.Size {
			return nil
		}
		if info.ModTime().After(bestTime) {
			best, bestTime = p, info.ModTime()
		}
		return nil
	})
	if best == "" {
		return "", fmt.Errorf("download finished but %q not found under %s (is --downloads the slskd downloads dir?)", base, d.Config.DownloadsDir)
	}
	return best, nil
}

// importFile moves a finished download into the library and removes the
// emptied directories it leaves in the slskd downloads directory.
func (d *Downloader) importFile(t tracks.Track, src string, c *results.Candidate) (string, error) {
	return d.place(src, d.Library.Path(t, c, slash(c.Filename)))
}

func (d *Downloader) place(src, dest string) (string, error) {
	dest, err := d.Library.Place(src, dest)
	if err == nil {
		d.pruneEmptyDirs(filepath.Dir(src))
	}
	return dest, err
}

// pruneEmptyDirs removes now-empty directories from dir up to (not including)
// the downloads root.
func (d *Downloader) pruneEmptyDirs(dir string) {
	root, err := filepath.Abs(d.Config.DownloadsDir)
	if err != nil {
		return
	}
	for {
		abs, err := filepath.Abs(dir)
		if err != nil || abs == root || !strings.HasPrefix(abs, root+string(filepath.Separator)) {
			return
		}
		if os.Remove(abs) != nil { // fails if not empty
			return
		}
		dir = filepath.Dir(abs)
	}
}
