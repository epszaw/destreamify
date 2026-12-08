// Package archive is the Internet Archive download strategy. It searches
// archive.org items (usually albums) and downloads their audio files over
// HTTP. Only items under a Creative Commons license or dedication are used,
// and the Live Music Archive is left out: its concert recordings would match
// studio tracks by name.
package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"destreamify/internal/library"
	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/source"
	"destreamify/internal/tracks"
)

// Name is the strategy name, as given to --sources.
const Name = "archive"

// filter limits searches to audio items that may be shared.
const filter = `mediatype:(audio) AND licenseurl:(*creativecommons.org*) AND -collection:(etree)`

// Config tunes the strategy.
type Config struct {
	BaseURL         string         // default https://archive.org
	Formats         source.Formats // allowed formats, best first
	MinBitrate      int            // kbps; lossy files below are dropped (0 = keep all)
	AutoThreshold   float64        // >= : found
	ReviewThreshold float64        // >= : review; below: ignored
	MaxCandidates   int            // candidates kept per track
	MaxItems        int            // items checked per search query (default 5)
	Timeout         time.Duration  // per API request (default 90s: archive.org is often slow)
	StallTimeout    time.Duration  // give up on a download that stops progressing (default 90s)
}

// Strategy is the Internet Archive source.Strategy.
type Strategy struct {
	Client  *http.Client     // default http.DefaultClient
	Limiter *rate.Limiter    // API requests; nil: no limit
	Library *library.Library // where finished files go
	Config  Config
	// Logf receives progress lines; may be nil.
	Logf func(format string, args ...any)

	mu    sync.Mutex
	items map[string]*itemMeta // metadata cache by identifier
}

var _ source.Strategy = (*Strategy)(nil)

func (s *Strategy) Name() string { return Name }

func (s *Strategy) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Strategy) base() string {
	if s.Config.BaseURL != "" {
		return strings.TrimRight(s.Config.BaseURL, "/")
	}
	return "https://archive.org"
}

func (s *Strategy) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return http.DefaultClient
}

// ------------------------------------------------------------------ search

// Queries returns the archive.org search queries for a track, most specific
// first, without the license filter.
func Queries(w match.Want) []string {
	artist := phrase(match.PrimaryArtist(w.Artist))
	title := phrase(match.CleanTitle(w.Title))
	album := phrase(match.BaseTitle(w.Album))
	if artist == "" || title == "" {
		return nil
	}
	var qs []string
	if album != "" {
		qs = append(qs, "creator:("+artist+") AND title:("+album+")")
	}
	// The track title is in an item's title for singles and in its
	// description (the track list) for albums. creator is sometimes written
	// differently, hence the last, free-text query.
	qs = append(qs, "creator:("+artist+") AND ("+title+")", "("+artist+") AND ("+title+")")
	return qs
}

// phrase quotes s as a search phrase.
func phrase(s string) string {
	s = strings.Join(strings.Fields(strings.NewReplacer(`\`, " ", `"`, " ").Replace(s)), " ")
	if s == "" {
		return ""
	}
	return `"` + s + `"`
}

// Search looks for the track in archive.org items and returns ranked candidates.
func (s *Strategy) Search(ctx context.Context, t tracks.Track) results.Result {
	now := time.Now()
	res := results.Result{Track: t, SearchedAt: &now}
	want := t.Want()
	byKey := map[string]results.Candidate{}
	seen := map[string]bool{}

	var lastErr error
	for _, q := range Queries(want) {
		res.Queries = append(res.Queries, Name+": "+q)
		ids, err := s.search(ctx, q)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		best := 0.0
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			it, err := s.item(ctx, id)
			if err != nil {
				lastErr = err
				if ctx.Err() != nil {
					break
				}
				continue
			}
			for _, f := range it.Files {
				c, ok := s.candidate(want, id, it, f)
				if !ok {
					continue
				}
				key := id + "\x00" + f.Name
				if old, ok := byKey[key]; !ok || c.Score > old.Score {
					byKey[key] = c
				}
				best = max(best, c.Score)
			}
		}
		if best >= s.Config.AutoThreshold || ctx.Err() != nil {
			break
		}
	}

	cands := make([]results.Candidate, 0, len(byKey))
	for _, c := range byKey {
		cands = append(cands, c)
	}
	source.Rank(cands, s.Config.Formats, s.Config.AutoThreshold)
	if n := s.Config.MaxCandidates; n > 0 && len(cands) > n {
		cands = cands[:n]
	}
	res.Candidates = cands
	switch {
	case len(cands) > 0 && cands[0].Score >= s.Config.AutoThreshold:
		res.Status = results.Found
	case len(cands) > 0:
		res.Status = results.Review
	case ctx.Err() != nil:
		res.Status, res.Error = results.Error, ctx.Err().Error()
	case lastErr != nil:
		res.Status, res.Error = results.Error, lastErr.Error()
	default:
		res.Status = results.Missing
	}
	return res
}

func (s *Strategy) candidate(want match.Want, id string, it *itemMeta, f fileMeta) (results.Candidate, bool) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
	if !source.IsAudio(ext) || !s.Config.Formats.Allows(ext) {
		return results.Candidate{}, false
	}
	bitrate := f.bitrate()
	if s.Config.MinBitrate > 0 && !results.IsLossless(ext) && bitrate > 0 && bitrate < s.Config.MinBitrate {
		return results.Candidate{}, false
	}
	length := parseLength(f.Length)
	score := match.Rate(want, f.path(it, ext), length).Total
	if score < s.Config.ReviewThreshold {
		return results.Candidate{}, false
	}
	return results.Candidate{
		Source:   Name,
		Username: id,
		Filename: f.Name,
		Size:     parseInt(f.Size),
		Ext:      ext,
		BitRate:  bitrate,
		Length:   length,
		FreeSlot: true,
		Score:    score,
	}, true
}

// search runs one advanced search and returns item identifiers, most
// downloaded first.
func (s *Strategy) search(ctx context.Context, q string) ([]string, error) {
	n := s.Config.MaxItems
	if n <= 0 {
		n = 5
	}
	v := url.Values{
		"q":      {q + " AND " + filter},
		"fl[]":   {"identifier"},
		"sort[]": {"downloads desc"},
		"rows":   {strconv.Itoa(n)},
		"output": {"json"},
	}
	var out struct {
		Response struct {
			Docs []struct {
				Identifier string `json:"identifier"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := s.getJSON(ctx, s.base()+"/advancedsearch.php?"+v.Encode(), &out); err != nil {
		return nil, fmt.Errorf("archive.org search: %w", err)
	}
	ids := make([]string, 0, len(out.Response.Docs))
	for _, d := range out.Response.Docs {
		if d.Identifier != "" {
			ids = append(ids, d.Identifier)
		}
	}
	return ids, nil
}

// itemMeta is the part of an item's metadata the strategy uses.
type itemMeta struct {
	Metadata struct {
		Title   text `json:"title"`
		Creator text `json:"creator"`
	} `json:"metadata"`
	Files []fileMeta `json:"files"`
}

type fileMeta struct {
	Name    string `json:"name"`
	Format  string `json:"format"`
	Size    string `json:"size"`
	Length  string `json:"length"`
	Title   string `json:"title"`
	Creator string `json:"creator"`
	Album   string `json:"album"`
	Track   string `json:"track"`
	Bitrate string `json:"bitrate"`
}

// path is a Soulseek-like path for matching: Creator/Album/NN Title.ext.
func (f fileMeta) path(it *itemMeta, ext string) string {
	clean := func(s string) string { return strings.NewReplacer("/", " ", `\`, " ").Replace(strings.TrimSpace(s)) }
	creator := cmp(f.Creator, string(it.Metadata.Creator))
	album := cmp(f.Album, string(it.Metadata.Title))
	title := f.Title
	if title == "" {
		title = strings.TrimSuffix(path.Base(f.Name), path.Ext(f.Name))
	} else if f.Track != "" {
		title = f.Track + " " + title
	}
	return clean(creator) + "/" + clean(album) + "/" + clean(title) + "." + ext
}

func cmp(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// bitrate in kbps from the bitrate field or a format such as "128Kbps MP3";
// 0 when unknown (VBR MP3, lossless).
func (f fileMeta) bitrate() int {
	if n := parseInt(f.Bitrate); n > 0 {
		return int(n)
	}
	if i := strings.Index(strings.ToLower(f.Format), "kbps"); i > 0 {
		return int(parseInt(f.Format[:i]))
	}
	return 0
}

// text is a metadata value that archive.org gives as a string or a list.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
		return nil
	}
	var l []string
	if err := json.Unmarshal(b, &l); err != nil {
		return nil // anything else: unknown
	}
	*t = text(strings.Join(l, "; "))
	return nil
}

func parseInt(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

// parseLength reads "245.3" (seconds) or "4:05" / "1:02:03".
func parseLength(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if !strings.Contains(s, ":") {
		f, _ := strconv.ParseFloat(s, 64)
		return int(f + 0.5)
	}
	total := 0
	for _, p := range strings.Split(s, ":") {
		n, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0
		}
		total = total*60 + int(n)
	}
	return total
}

func (s *Strategy) item(ctx context.Context, id string) (*itemMeta, error) {
	s.mu.Lock()
	it, ok := s.items[id]
	s.mu.Unlock()
	if ok {
		return it, nil
	}
	it = &itemMeta{}
	if err := s.getJSON(ctx, s.base()+"/metadata/"+url.PathEscape(id), it); err != nil {
		return nil, fmt.Errorf("archive.org item %s: %w", id, err)
	}
	s.mu.Lock()
	if s.items == nil {
		s.items = map[string]*itemMeta{}
	}
	s.items[id] = it
	s.mu.Unlock()
	return it, nil
}

// getJSON fetches an API URL, retrying server errors and timeouts: archive.org
// is often slow or overloaded.
func (s *Strategy) getJSON(ctx context.Context, u string, out any) error {
	timeout := s.Config.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		if s.Limiter != nil {
			if err := s.Limiter.Wait(ctx); err != nil {
				return err
			}
		}
		var retry bool
		retry, err = s.getOnce(ctx, u, timeout, out)
		if err == nil || !retry || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func (s *Strategy) getOnce(ctx context.Context, u string, timeout time.Duration, out any) (retry bool, err error) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return true, err
	}
	return false, nil
}

// ---------------------------------------------------------------- download

var errStalled = errors.New("download stalled")

// Download fetches the candidates in order until one succeeds.
func (s *Strategy) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(source.Progress)) (string, []results.Candidate, error) {
	if report == nil {
		report = func(source.Progress) {}
	}
	cands = append([]results.Candidate(nil), cands...)
	attempts := 0
	for i := range cands {
		c := &cands[i]
		if c.Failed != "" {
			continue
		}
		attempts++
		p := source.Progress{Stage: source.StageConnecting, Peer: c.Username, Attempt: attempts, Candidates: len(cands), Size: c.Size}
		report(p)
		dest, err := s.fetch(ctx, t, c, func(done, size int64) {
			p.Stage, p.Transferred, p.Size = source.StageTransferring, done, size
			report(p)
		})
		if err == nil {
			return dest, cands, nil
		}
		if ctx.Err() != nil {
			return "", cands, ctx.Err()
		}
		c.Failed = err.Error()
		s.logf("  ✗ %s from archive.org/%s: %v", c.Filename, c.Username, err)
	}
	return "", cands, errors.New("all candidates failed")
}

func (s *Strategy) fetch(ctx context.Context, t tracks.Track, c *results.Candidate, progress func(done, size int64)) (string, error) {
	dest := s.Library.Path(t, c, c.Filename)
	if _, err := os.Stat(dest); err == nil && !s.Library.Overwrite {
		return dest, nil
	}
	var segs []string
	for _, p := range strings.Split(c.Filename, "/") {
		segs = append(segs, url.PathEscape(p))
	}
	u := s.base() + "/download/" + url.PathEscape(c.Username) + "/" + strings.Join(segs, "/")

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	size := resp.ContentLength
	if size <= 0 {
		size = c.Size
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	part := dest + ".part"
	f, err := os.Create(part)
	if err != nil {
		return "", err
	}
	defer os.Remove(part) // left over only when the download failed

	// Watchdog: cancel the request when no bytes arrive for StallTimeout.
	stall := s.Config.StallTimeout
	if stall <= 0 {
		stall = 90 * time.Second
	}
	var mu sync.Mutex
	last := time.Now()
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(min(stall/4, time.Second))
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				mu.Lock()
				idle := time.Since(last)
				mu.Unlock()
				if idle > stall {
					cancel(errStalled)
					return
				}
			}
		}
	}()

	var got int64
	lastReport := time.Time{}
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				f.Close()
				return "", err
			}
			got += int64(n)
			mu.Lock()
			last = time.Now()
			mu.Unlock()
			if time.Since(lastReport) > 250*time.Millisecond {
				progress(got, size)
				lastReport = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			if errors.Is(context.Cause(rctx), errStalled) {
				return "", errStalled
			}
			return "", rerr
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if size > 0 && got != size {
		return "", fmt.Errorf("got %d of %d bytes", got, size)
	}
	progress(got, got)
	return s.Library.Place(part, dest)
}
