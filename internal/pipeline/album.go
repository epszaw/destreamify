package pipeline

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
)

// albumExtras are the non-audio files of an album folder that are downloaded
// with it: cover art and rip logs.
var albumExtras = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "webp": true, "gif": true,
	"cue": true, "log": true,
}

// Album is a folder of one peer that holds several wanted tracks.
type Album struct {
	Username string
	Dir      string              // remote folder path
	Files    []slskd.EnqueueFile // every file of the folder to download, wanted tracks included
	Extras   []slskd.EnqueueFile // the files of Files that are not wanted tracks
	Matched  int                 // how many wanted tracks the folder holds
}

// AlbumResult is the outcome of SearchAlbum.
type AlbumResult struct {
	Queries []string
	// Album is the best folder, or nil when no folder holds enough tracks.
	Album *Album
	// Tracks has one result per wanted track, in order: Found with the folder's
	// file as the first candidate (AlbumFile set), or Pending when the folder
	// does not hold the track and it needs a search of its own.
	Tracks []results.Result
	Err    error // the last search error, when no folder was found
}

// AlbumQueries returns search strings for an album, most specific first.
// Soulseek matches every word against the whole remote path, so a query for
// the artist and the album returns every file of a folder named after them.
func AlbumQueries(artist, album string) []string {
	a := match.QueryText(match.PrimaryArtist(artist))
	al := match.QueryText(match.BaseTitle(album))
	if al == "" {
		return nil
	}
	qs := []string{strings.TrimSpace(a + " " + al)}
	// Album only, for artist names the server filters out. Short names alone
	// match too many unrelated folders.
	if a != "" && (len(strings.Fields(al)) >= 2 || utf8.RuneCountInString(al) >= 6) {
		qs = append(qs, al)
	}
	return qs
}

// albumFolder collects the files of one remote folder from search responses.
type albumFolder struct {
	peer  slskd.SearchResponse // peer details; Files unused
	dir   string
	files []slskd.File
	seen  map[string]bool
}

func remoteDir(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[:i]
	}
	return ""
}

func fileExt(f slskd.File) string {
	ext := strings.ToLower(strings.TrimPrefix(f.Extension, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(path.Ext(slash(f.Filename)), "."))
	}
	return ext
}

// SearchAlbum looks for one peer folder that holds at least min of the wanted
// tracks, which must be from the same album. It runs AlbumQueries until a
// folder holds enough of them.
func (s *Searcher) SearchAlbum(ctx context.Context, ts []tracks.Track, min int) AlbumResult {
	now := time.Now()
	var out AlbumResult
	if len(ts) == 0 {
		return out
	}
	wants := make([]match.Want, len(ts))
	for i, t := range ts {
		wants[i] = t.Want()
	}

	folders := map[string]*albumFolder{}
	var order []*albumFolder // deterministic evaluation order
	var best *albumFolder
	var picked []results.Candidate
	var has []bool
	var lastErr error
	for _, q := range AlbumQueries(ts[0].Artist, ts[0].Album) {
		if err := s.Limiter.Wait(ctx); err != nil {
			lastErr = err
			break
		}
		out.Queries = append(out.Queries, q)
		responses, err := s.Client.Search(ctx, q, s.Config.Search)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		for _, r := range responses {
			for _, f := range r.Files {
				key := r.Username + "\x00" + remoteDir(f.Filename)
				fo := folders[key]
				if fo == nil {
					peer := r
					peer.Files = nil
					fo = &albumFolder{peer: peer, dir: remoteDir(f.Filename), seen: map[string]bool{}}
					folders[key] = fo
					order = append(order, fo)
				}
				if !fo.seen[f.Filename] {
					fo.seen[f.Filename] = true
					fo.files = append(fo.files, f)
				}
			}
		}
		// The album-only fallback costs a search; a folder that already holds
		// enough tracks is good enough.
		if best, picked, has = s.bestFolder(wants, order, min); best != nil {
			break
		}
	}

	out.Tracks = make([]results.Result, len(ts))
	for i, t := range ts {
		out.Tracks[i] = results.Result{Track: t, Status: results.Pending, Queries: out.Queries, SearchedAt: &now}
	}
	if best == nil {
		out.Err = lastErr
		if ctx.Err() != nil {
			out.Err = ctx.Err()
		}
		return out
	}

	out.Album = s.albumFiles(best, picked, has)
	for i := range ts {
		if !has[i] {
			continue
		}
		c := picked[i]
		c.AlbumFile = true
		cands := []results.Candidate{c}
		// Other folders' copies of the track, should the folder's peer fail.
		var others []results.Candidate
		for _, fo := range order {
			for _, f := range fo.files {
				if fo.peer.Username == c.Username && f.Filename == c.Filename {
					continue
				}
				if o, ok := s.candidate(wants[i], fo.peer, f); ok {
					others = append(others, o)
				}
			}
		}
		Rank(others, s.Config.Formats, s.Config.AutoThreshold)
		cands = append(cands, others...)
		if n := s.Config.MaxCandidates; n > 0 && len(cands) > n {
			cands = cands[:n]
		}
		out.Tracks[i].Candidates = cands
		out.Tracks[i].Status = results.Found
	}
	return out
}

func count(bs []bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// bestFolder returns the folder that holds the most wanted tracks (at least
// min), preferring better formats and faster peers, with the file picked for
// each wanted track.
func (s *Searcher) bestFolder(wants []match.Want, folders []*albumFolder, min int) (*albumFolder, []results.Candidate, []bool) {
	var best *albumFolder
	var bestPicked []results.Candidate
	var bestHas []bool
	bestN := 0
	for _, fo := range folders {
		picked, has := s.assign(wants, fo)
		n := count(has)
		if n < max(min, 1) {
			continue
		}
		if best == nil || s.betterFolder(n, rep(picked, has), bestN, rep(bestPicked, bestHas)) {
			best, bestPicked, bestHas, bestN = fo, picked, has, n
		}
	}
	return best, bestPicked, bestHas
}

// rep is the candidate that stands for a folder when folders are compared.
func rep(picked []results.Candidate, has []bool) results.Candidate {
	for i, h := range has {
		if h {
			return picked[i]
		}
	}
	return results.Candidate{}
}

func (s *Searcher) betterFolder(an int, a results.Candidate, bn int, b results.Candidate) bool {
	if an != bn {
		return an > bn
	}
	f := s.Config.Formats
	if pa, pb := f.Rank(a.Ext), f.Rank(b.Ext); pa != pb {
		return pa < pb
	}
	if qa, qb := qualityTier(a), qualityTier(b); qa != qb {
		return qa < qb
	}
	if a.FreeSlot != b.FreeSlot {
		return a.FreeSlot
	}
	if a.QueueLength != b.QueueLength {
		return a.QueueLength < b.QueueLength
	}
	return a.UploadSpeed > b.UploadSpeed
}

// assign matches wanted tracks to the files of a folder: confident matches
// only, best scores first, each file used once.
func (s *Searcher) assign(wants []match.Want, fo *albumFolder) ([]results.Candidate, []bool) {
	type pair struct {
		w, f int
		c    results.Candidate
	}
	var ps []pair
	for wi, w := range wants {
		for fi, f := range fo.files {
			if c, ok := s.candidate(w, fo.peer, f); ok && c.Score >= s.Config.AutoThreshold {
				ps = append(ps, pair{wi, fi, c})
			}
		}
	}
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].c.Score > ps[j].c.Score })
	picked := make([]results.Candidate, len(wants))
	has := make([]bool, len(wants))
	used := map[int]bool{}
	for _, p := range ps {
		if has[p.w] || used[p.f] {
			continue
		}
		picked[p.w], has[p.w], used[p.f] = p.c, true, true
	}
	return picked, has
}

// albumFiles lists what to download from the folder: the audio files in the
// formats of the picked tracks (so a folder with both FLAC and MP3 copies is
// not fetched twice), cover art and rip logs.
func (s *Searcher) albumFiles(fo *albumFolder, picked []results.Candidate, has []bool) *Album {
	a := &Album{Username: fo.peer.Username, Dir: fo.dir, Matched: count(has)}
	wanted, exts := map[string]bool{}, map[string]bool{}
	for i, h := range has {
		if h {
			wanted[picked[i].Filename] = true
			exts[picked[i].Ext] = true
		}
	}
	for _, f := range fo.files {
		ext := fileExt(f)
		keep := albumExtras[ext]
		if audioExts[ext] {
			keep = exts[ext] && !(s.Config.MinBitrate > 0 && !results.IsLossless(ext) && f.BitRate > 0 && f.BitRate < s.Config.MinBitrate)
		}
		if !keep && !wanted[f.Filename] {
			continue
		}
		e := slskd.EnqueueFile{Filename: f.Filename, Size: f.Size}
		a.Files = append(a.Files, e)
		if !wanted[f.Filename] {
			a.Extras = append(a.Extras, e)
		}
	}
	return a
}

// EnqueueAlbum queues every file of the album folder at its peer in one
// request, skipping files that slskd already has from an earlier attempt.
// The wanted tracks are then downloaded with Download (it follows the queued
// transfers) and the other files with FetchFiles.
func (d *Downloader) EnqueueAlbum(ctx context.Context, a *Album) error {
	if d.coolingDown(a.Username) {
		return fmt.Errorf("peer %s is cooling down", a.Username)
	}
	existing, err := d.Client.UserDownloads(ctx, a.Username)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, t := range existing {
		if t.Completed() && !t.Succeeded() {
			d.remove(a.Username, t.ID) // failed earlier: try again
			continue
		}
		have[t.Filename] = true
	}
	var todo []slskd.EnqueueFile
	for _, f := range a.Files {
		if !have[f.Filename] {
			todo = append(todo, f)
		}
	}
	return d.Client.EnqueueFiles(ctx, a.Username, todo)
}

// FetchFiles waits for queued downloads from a peer and moves each finished
// file into dir under its remote name. It gives up on the rest, cancelling
// them in slskd, when none of them progresses for --queue-timeout. It returns
// how many files were moved.
func (d *Downloader) FetchFiles(ctx context.Context, user string, files []slskd.EnqueueFile, dir string) (int, error) {
	left := map[string]slskd.EnqueueFile{}
	for _, f := range files {
		left[f.Filename] = f
	}
	got := 0
	lastChange, lastBytes := time.Now(), int64(-1)
	ticker := time.NewTicker(d.Config.PollInterval)
	defer ticker.Stop()
	for len(left) > 0 {
		select {
		case <-ctx.Done():
			return got, ctx.Err()
		case <-ticker.C:
		}
		now := time.Now()
		ts, err := d.Client.UserDownloads(ctx, user)
		if err != nil {
			if now.Sub(lastChange) > d.Config.QueueTimeout {
				return got, err
			}
			continue
		}
		var bytes int64
		var active []string
		for _, t := range ts {
			f, ok := left[t.Filename]
			if !ok {
				continue
			}
			switch {
			case t.Succeeded():
				delete(left, t.Filename)
				lastChange = now
				c := results.Candidate{Username: user, Filename: f.Filename, Size: f.Size}
				src, err := d.waitLocate(ctx, &c)
				if err == nil {
					_, err = d.place(src, filepath.Join(dir, sanitizeFile(path.Base(slash(f.Filename)))))
				}
				if err != nil {
					d.logf("  ✗ %s from %s: %v", path.Base(slash(f.Filename)), user, err)
					continue
				}
				got++
			case t.Completed():
				delete(left, t.Filename)
				lastChange = now
				d.remove(user, t.ID)
				d.logf("  ✗ %s from %s: %s %s", path.Base(slash(f.Filename)), user, t.State, t.Exception)
			default:
				bytes += t.BytesTransferred
				active = append(active, t.ID)
			}
		}
		if bytes != lastBytes {
			lastBytes, lastChange = bytes, now
		}
		if now.Sub(lastChange) > d.Config.QueueTimeout {
			for _, id := range active {
				d.cancel(user, id)
			}
			return got, fmt.Errorf("%d file(s) did not finish: %w", len(left), errQueueTimeout)
		}
	}
	return got, nil
}
