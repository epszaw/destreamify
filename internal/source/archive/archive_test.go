package archive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"destreamify/internal/library"
	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/source"
	"destreamify/internal/tracks"
)

// fakeArchive serves the archive.org API for one CC album item "kml-album".
type fakeArchive struct {
	t        *testing.T
	mu       sync.Mutex
	searches []string // q parameters
	metadata int      // metadata requests
	fail502  int      // answer this many API requests with 502 first
	hang     bool     // downloads send a few bytes, then stall
}

func (f *fakeArchive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if f.fail502 > 0 && !strings.HasPrefix(r.URL.Path, "/download/") {
		f.fail502--
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	f.mu.Unlock()
	enc := json.NewEncoder(w)
	switch {
	case r.URL.Path == "/advancedsearch.php":
		q := r.URL.Query().Get("q")
		f.mu.Lock()
		f.searches = append(f.searches, q)
		f.mu.Unlock()
		if !strings.Contains(q, "licenseurl:(*creativecommons.org*)") || r.URL.Query().Get("output") != "json" {
			f.t.Errorf("search without the license filter: %q", r.URL.RawQuery)
		}
		docs := []map[string]string{}
		if strings.Contains(q, `"Kevin MacLeod"`) {
			docs = append(docs, map[string]string{"identifier": "kml-album"})
		}
		_ = enc.Encode(map[string]any{"response": map[string]any{"docs": docs}})
	case r.URL.Path == "/metadata/kml-album":
		f.mu.Lock()
		f.metadata++
		f.mu.Unlock()
		_ = enc.Encode(map[string]any{
			"metadata": map[string]any{"title": "Royalty Free", "creator": []string{"Kevin MacLeod"}},
			"files": []map[string]string{
				{"name": "01 Monkeys Spinning Monkeys.flac", "format": "Flac", "size": "40", "length": "125.07", "title": "Monkeys Spinning Monkeys", "track": "01"},
				{"name": "01 Monkeys Spinning Monkeys.mp3", "format": "VBR MP3", "size": "20", "length": "02:05", "title": "Monkeys Spinning Monkeys", "track": "01"},
				{"name": "02 Sneaky Snitch.ogg", "format": "Ogg Vorbis", "size": "30", "length": "140"},
				{"name": "02 Sneaky Snitch.mp3", "format": "64Kbps MP3", "size": "10", "length": "140"},
				{"name": "cover.png", "format": "PNG", "size": "5"},
			},
		})
	case strings.HasPrefix(r.URL.Path, "/download/kml-album/"):
		name := strings.TrimPrefix(r.URL.Path, "/download/kml-album/")
		size := map[string]int{"01 Monkeys Spinning Monkeys.flac": 40, "01 Monkeys Spinning Monkeys.mp3": 20}[name]
		if size == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if f.hang {
			_, _ = w.Write(make([]byte, 5))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = w.Write(make([]byte, size))
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func newStrategy(t *testing.T, fake *fakeArchive) (*Strategy, string) {
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	lib := t.TempDir()
	return &Strategy{
		Library: &library.Library{Dir: lib},
		Config: Config{
			BaseURL: srv.URL, Formats: source.Formats{"flac", "mp3"}, MinBitrate: 128,
			AutoThreshold: 0.85, ReviewThreshold: 0.65, MaxCandidates: 10,
			Timeout: 5 * time.Second, StallTimeout: 300 * time.Millisecond,
		},
	}, lib
}

var monkeys = tracks.Track{Artist: "Kevin MacLeod", Title: "Monkeys Spinning Monkeys", Duration: 125}

func TestQueries(t *testing.T) {
	got := Queries(match.Want{Artist: `Kevin "KM" MacLeod; Other`, Title: "Song (feat. X)", Album: "Album (Remastered)"})
	want := []string{
		`creator:("Kevin KM MacLeod") AND title:("Album")`,
		`creator:("Kevin KM MacLeod") AND ("Song")`,
		`("Kevin KM MacLeod") AND ("Song")`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("Queries = %q\nwant %q", got, want)
	}
}

func TestSearch(t *testing.T) {
	fake := &fakeArchive{t: t, fail502: 1}
	s, _ := newStrategy(t, fake)
	res := s.Search(context.Background(), monkeys)
	if res.Status != results.Found {
		t.Fatalf("status %s: %+v", res.Status, res)
	}
	// FLAC first, then the MP3 derivative; Sneaky Snitch and the cover do not match.
	if len(res.Candidates) != 2 || res.Candidates[0].Ext != "flac" || res.Candidates[1].Ext != "mp3" {
		t.Fatalf("candidates %+v", res.Candidates)
	}
	c := res.Candidates[0]
	if c.Source != Name || c.Username != "kml-album" || c.Filename != "01 Monkeys Spinning Monkeys.flac" || c.Size != 40 || c.Length != 125 {
		t.Errorf("candidate %+v", c)
	}
	if len(fake.searches) != 1 {
		t.Errorf("searched again after a confident match: %q", fake.searches)
	}

	// Another track of the same item: the metadata is cached.
	res = s.Search(context.Background(), tracks.Track{Artist: "Kevin MacLeod", Title: "Sneaky Snitch"})
	if fake.metadata != 1 {
		t.Errorf("metadata fetched %d times", fake.metadata)
	}
	// The 64 kbps MP3 is below --min-bitrate, the OGG is not an allowed format.
	if res.Status != results.Missing {
		t.Errorf("sneaky snitch: %s %+v", res.Status, res.Candidates)
	}

	if res := s.Search(context.Background(), tracks.Track{Artist: "Nobody", Title: "Nothing"}); res.Status != results.Missing || len(res.Queries) != 2 {
		t.Errorf("missing: %+v", res)
	}
}

func TestDownload(t *testing.T) {
	fake := &fakeArchive{t: t}
	s, lib := newStrategy(t, fake)
	cands := []results.Candidate{
		{Source: Name, Username: "kml-album", Filename: "gone.flac", Ext: "flac", Size: 1},
		{Source: Name, Username: "kml-album", Filename: "01 Monkeys Spinning Monkeys.mp3", Ext: "mp3", Size: 20},
	}
	var last source.Progress
	dest, got, err := s.Download(context.Background(), monkeys, cands, func(p source.Progress) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(lib, "Kevin MacLeod", "Kevin MacLeod - Monkeys Spinning Monkeys.mp3"); dest != want {
		t.Errorf("dest %s, want %s", dest, want)
	}
	if st, err := os.Stat(dest); err != nil || st.Size() != 20 {
		t.Errorf("file: %v %v", st, err)
	}
	if got[0].Failed == "" || got[1].Failed != "" || cands[0].Failed != "" {
		t.Errorf("failures: %+v", got)
	}
	if last.Stage != source.StageTransferring || last.Transferred != 20 || last.Attempt != 2 {
		t.Errorf("last progress %+v", last)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error("part file left")
	}
}

func TestDownloadStall(t *testing.T) {
	fake := &fakeArchive{t: t, hang: true}
	s, lib := newStrategy(t, fake)
	cands := []results.Candidate{{Source: Name, Username: "kml-album", Filename: "01 Monkeys Spinning Monkeys.mp3", Ext: "mp3", Size: 40}}
	_, got, err := s.Download(context.Background(), monkeys, cands, nil)
	if err == nil || !strings.Contains(got[0].Failed, "stalled") {
		t.Fatalf("err %v, failed %q", err, got[0].Failed)
	}
	var left []string
	_ = filepath.Walk(lib, func(p string, i os.FileInfo, err error) error {
		if err == nil && !i.IsDir() {
			left = append(left, p)
		}
		return nil
	})
	if len(left) != 0 {
		t.Errorf("files left: %v", left)
	}
}

func TestDownloadPaused(t *testing.T) {
	fake := &fakeArchive{t: t, hang: true}
	s, _ := newStrategy(t, fake)
	s.Config.StallTimeout = time.Minute
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel(source.ErrPaused)
	}()
	cands := []results.Candidate{{Source: Name, Username: "kml-album", Filename: "01 Monkeys Spinning Monkeys.mp3", Ext: "mp3", Size: 40}}
	_, got, err := s.Download(ctx, monkeys, cands, nil)
	if err == nil || got[0].Failed != "" {
		t.Errorf("paused download: err %v, failed %q (should stay untried)", err, got[0].Failed)
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]int{"125.07": 125, "02:05": 125, "1:02:03": 3723, "": 0, "x": 0} {
		if got := parseLength(in); got != want {
			t.Errorf("parseLength(%q) = %d, want %d", in, got, want)
		}
	}
	if b := (fileMeta{Format: "128Kbps MP3"}).bitrate(); b != 128 {
		t.Errorf("bitrate %d", b)
	}
	if b := (fileMeta{Format: "VBR MP3", Bitrate: "245"}).bitrate(); b != 245 {
		t.Errorf("bitrate %d", b)
	}
}
