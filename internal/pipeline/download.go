package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
)

// DownloadConfig tunes the download phase.
type DownloadConfig struct {
	DownloadsDir string        // slskd downloads directory as seen from this machine
	OutputDir    string        // where finished files are moved
	Flat         bool          // put every file directly into OutputDir (no Artist/Album dirs)
	QueueTimeout time.Duration // give up on a peer whose queue does not move
	StallTimeout time.Duration // give up on a transfer that stops progressing
	PollInterval time.Duration
	PerPeer      int           // max simultaneous transfers from one peer (default 1)
	PeerCooldown time.Duration // skip a peer this long after it was overwhelmed/unreachable
	LocateWait   time.Duration // how long to wait for slskd to move a finished file (default 30s)
	Overwrite    bool          // replace a file already at the destination (otherwise it is kept)
}

// Downloader fetches candidates through slskd and moves them into the library.
// It is safe for concurrent use; per-peer limits are shared across goroutines.
type Downloader struct {
	Client *slskd.Client
	Config DownloadConfig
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

// Stage is the step a track download is at.
type Stage int

const (
	StageWaitPeer     Stage = iota // every usable peer is busy with another track
	StageConnecting                // enqueue request sent to a peer
	StageQueued                    // waiting in the peer's upload queue
	StageTransferring              // bytes are flowing
	StageImporting                 // finished, moving into the library
)

// Progress describes the attempt in flight for one track.
type Progress struct {
	Stage       Stage
	Peer        string
	Attempt     int // 1-based number of the candidate being tried
	Candidates  int
	QueuePlace  int       // place in the peer's queue when known
	GiveUpAt    time.Time // StageQueued: when --queue-timeout moves on to the next candidate
	Transferred int64
	Size        int64
}

// Download tries candidates in rank order until one succeeds, skipping peers
// that are busy with another track or cooling down. It returns the library path
// and the candidates with failure reasons filled in. report (may be nil)
// receives progress updates.
func (d *Downloader) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(Progress)) (string, []results.Candidate, error) {
	if report == nil {
		report = func(Progress) {}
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
			report(Progress{Stage: StageWaitPeer, Attempt: attempts, Candidates: len(cands)})
			select {
			case <-ctx.Done():
				return "", cands, ctx.Err()
			case <-time.After(time.Second):
			}
			continue
		}

		c := &cands[idx]
		attempts++
		base := Progress{Peer: c.Username, Attempt: attempts, Candidates: len(cands), Size: c.Size}
		rep := func(s Stage, place int, done int64, giveUp time.Time) {
			p := base
			p.Stage, p.QueuePlace, p.Transferred, p.GiveUpAt = s, place, done, giveUp
			report(p)
		}
		rep(StageConnecting, 0, 0, time.Time{})
		local, err := d.fetch(ctx, t.Key(), c, rep)
		d.release(c.Username, err)
		if err != nil && errors.Is(context.Cause(ctx), ErrPaused) {
			d.abandon(c)
			return "", cands, ctx.Err()
		}
		if err == nil {
			rep(StageImporting, 0, c.Size, time.Time{})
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

// ErrPaused is the cause to cancel a Download's context with when the user
// pauses it: the transfer is then cancelled in slskd too, so it stops using
// the peer's queue slot and bandwidth. Plain cancellation (the run stops)
// leaves the transfer to slskd, and the next run picks it up.
var ErrPaused = errors.New("paused")

var (
	errQueueTimeout = errors.New("queued too long")
	errStalled      = errors.New("transfer stalled")
	errVanished     = errors.New("transfer disappeared from slskd")
	errSkipped      = errors.New("skipped while queued")
)

func (d *Downloader) fetch(ctx context.Context, key string, c *results.Candidate, rep func(Stage, int, int64, time.Time)) (string, error) {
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
			rep(StageTransferring, 0, t.BytesTransferred, time.Time{})
			if t.BytesTransferred != lastBytes {
				lastBytes, lastProgress = t.BytesTransferred, now
			} else if now.Sub(lastProgress) > d.Config.StallTimeout {
				d.cancel(c.Username, t.ID)
				return "", errStalled
			}
		default: // Requested, Queued, Initializing
			rep(StageQueued, t.PlaceInQueue, 0, start.Add(d.Config.QueueTimeout))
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

// importFile moves a finished download to <output>/<Artist>/<Album>/<Artist> - <Title>.<ext>,
// or to <output>/<Artist> - <Title>.<ext> in flat mode. A file of an album
// folder keeps its remote name and goes into AlbumDir.
func (d *Downloader) importFile(t tracks.Track, src string, c *results.Candidate) (string, error) {
	dest := d.Destination(t, c.Ext)
	if c.AlbumFile {
		dest = filepath.Join(d.AlbumDir(t), sanitizeFile(path.Base(slash(c.Filename))))
	}
	return d.place(src, dest)
}

// place moves src to dest unless a file is already there (and --force is off),
// then removes the emptied directories of src under the downloads root.
func (d *Downloader) place(src, dest string) (string, error) {
	if _, err := os.Stat(dest); err == nil && !d.Config.Overwrite {
		return dest, nil // already there; leave the download where it is
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(src, dest); err != nil {
		// Different filesystems: copy, then remove the source.
		if err := copyFile(src, dest); err != nil {
			return "", err
		}
		_ = os.Remove(src)
	}
	d.pruneEmptyDirs(filepath.Dir(src))
	return dest, nil
}

// Destination is the output path of a track with the given extension.
func (d *Downloader) Destination(t tracks.Track, ext string) string {
	artist := sanitize(match.PrimaryArtist(t.Artist))
	name := sanitize(artist+" - "+t.Title) + "." + ext
	if d.Config.Flat {
		return filepath.Join(d.Config.OutputDir, name)
	}
	parts := []string{d.Config.OutputDir, artist}
	if t.Album != "" {
		parts = append(parts, sanitize(t.Album))
	}
	return filepath.Join(append(parts, name)...)
}

// AlbumDir is the library folder of an album downloaded as a whole:
// <output>/<Artist>/<Album>, or <output>/<Artist> - <Album> in flat mode.
func (d *Downloader) AlbumDir(t tracks.Track) string {
	artist := sanitize(match.PrimaryArtist(t.Artist))
	if d.Config.Flat {
		return filepath.Join(d.Config.OutputDir, sanitize(artist+" - "+t.Album))
	}
	return filepath.Join(d.Config.OutputDir, artist, sanitize(t.Album))
}

// sanitizeFile is sanitize for a file name: the extension survives truncation.
func sanitizeFile(name string) string {
	ext := path.Ext(name)
	if len(ext) > 10 || strings.ContainsAny(ext, " ") {
		ext = ""
	}
	if ext == "" {
		return sanitize(name)
	}
	return sanitize(strings.TrimSuffix(name, ext)) + "." + sanitize(ext[1:])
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

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func sanitize(s string) string {
	s = strings.ReplaceAll(s, ": ", " - ")
	s = strings.Map(func(r rune) rune {
		switch r {
		case ':':
			return '-'
		case '/', '\\', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, s)
	s = strings.Trim(strings.Join(strings.Fields(s), " "), ". ")
	if r := []rune(s); len(r) > 120 {
		s = strings.TrimSpace(string(r[:120]))
	}
	if s == "" {
		s = "_"
	}
	return s
}
