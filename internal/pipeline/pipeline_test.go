package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
)

// fakeSlskd emulates the subset of the slskd API the pipeline uses. Downloads
// from "good" succeed by writing the file into downloadsDir; "bad" rejects.
type fakeSlskd struct {
	t            *testing.T
	downloadsDir string

	mu        sync.Mutex
	searches  []string
	enqueued  map[string]int              // username -> enqueue requests
	transfers map[string][]slskd.Transfer // username -> transfers
	deleted   []string                    // paths of DELETE /transfers/downloads requests
}

func (f *fakeSlskd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/api/v0")
	writeJSON := func(v any) { _ = json.NewEncoder(w).Encode(v) }

	switch {
	case r.Method == http.MethodPost && p == "/searches":
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.searches = append(f.searches, req["searchText"].(string))
		writeJSON(map[string]any{"id": req["id"], "state": "InProgress"})
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/responses"):
		writeJSON([]slskd.SearchResponse{
			{Username: "bad", HasFreeUploadSlot: true, Files: []slskd.File{
				{Filename: `@@b\Music\Radiohead\OK Computer\02 - Paranoid Android.flac`, Size: 111, Length: 383, Extension: "flac"},
			}},
			{Username: "good", HasFreeUploadSlot: true, Files: []slskd.File{
				{Filename: `@@g\Radiohead\1997 - OK Computer\02 Paranoid Android.flac`, Size: 222, Length: 384, Extension: "flac"},
				{Filename: `@@g\Radiohead\1997 - OK Computer\02 Paranoid Android (Live).flac`, Size: 223, Length: 400, Extension: "flac"},
				{Filename: `@@g\Radiohead\1997 - OK Computer\cover.jpg`, Size: 10},
			}},
			{Username: "mp3guy", Files: []slskd.File{
				{Filename: `@@m\mp3\Radiohead - Paranoid Android.mp3`, Size: 333, BitRate: 128, Length: 383, Extension: "mp3"},
			}},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/searches/"):
		writeJSON(map[string]any{"state": "Completed, TimedOut", "isComplete": true})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/searches/"):
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/transfers/downloads/"):
		user := strings.TrimPrefix(p, "/transfers/downloads/")
		var files []slskd.EnqueueFile
		_ = json.NewDecoder(r.Body).Decode(&files)
		if f.enqueued == nil {
			f.enqueued = map[string]int{}
		}
		f.enqueued[user]++
		for _, file := range files {
			t := slskd.Transfer{ID: user + "-1", Username: user, Filename: file.Filename, Size: file.Size}
			switch user {
			case "good":
				// Like real slskd: Succeeded is reported before the file is moved
				// from the incomplete dir into the downloads dir.
				t.State = "Completed, Succeeded"
				t.BytesTransferred = file.Size
				remote := strings.ReplaceAll(file.Filename, `\`, "/")
				dir := filepath.Join(f.downloadsDir, filepath.Base(filepath.Dir(remote)))
				size := file.Size
				go func() {
					time.Sleep(300 * time.Millisecond)
					_ = os.MkdirAll(dir, 0o755)
					_ = os.WriteFile(filepath.Join(dir, filepath.Base(remote)), make([]byte, size), 0o644)
				}()
			case "slow":
				t.State = "Queued, Remotely" // never starts
			case "busy":
				t.State = "Completed, Rejected"
				t.Exception = "Transfer rejected: Overwhelmed with requests; try again later."
			default:
				t.State = "Completed, Rejected"
				t.Exception = "File not shared."
			}
			f.transfers[user] = append(f.transfers[user], t)
		}
		w.WriteHeader(http.StatusCreated)
		writeJSON(map[string]any{"enqueued": files, "failed": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/transfers/downloads/"):
		user := strings.TrimPrefix(p, "/transfers/downloads/")
		ts := f.transfers[user]
		if len(ts) == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(map[string]any{"username": user, "directories": []any{map[string]any{"directory": "x", "files": ts}}})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/transfers/downloads/"):
		f.deleted = append(f.deleted, p)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestSearchAndDownload(t *testing.T) {
	tmp := t.TempDir()
	fake := &fakeSlskd{t: t, downloadsDir: filepath.Join(tmp, "downloads"), transfers: map[string][]slskd.Transfer{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	client := slskd.New(srv.URL, "test-key")
	ctx := context.Background()

	track := tracks.Track{Artist: "Radiohead", Title: "Paranoid Android", Album: "OK Computer", Duration: 383}

	s := &Searcher{
		Client:  client,
		Limiter: rate.NewLimiter(rate.Inf, 1),
		Config: SearchConfig{
			Formats: Formats{"flac", "mp3"}, MinBitrate: 192,
			AutoThreshold: 0.85, ReviewThreshold: 0.65, MaxCandidates: 10,
			Search: slskd.SearchOptions{Timeout: time.Second, PollInterval: time.Millisecond},
		},
	}
	res := s.SearchTrack(ctx, track)
	if res.Status != results.Found {
		t.Fatalf("status = %s, want found (%+v)", res.Status, res)
	}
	if len(fake.searches) != 1 {
		t.Errorf("expected to stop after first confident query, ran %q", fake.searches)
	}
	if len(res.Candidates) != 2 {
		t.Fatalf("want 2 candidates (live, jpg and 128k mp3 dropped), got %+v", res.Candidates)
	}
	for _, c := range res.Candidates {
		if c.Ext != "flac" || strings.Contains(c.Filename, "Live") {
			t.Errorf("unexpected candidate %+v", c)
		}
	}

	d := &Downloader{
		Client: client,
		Config: DownloadConfig{
			DownloadsDir: fake.downloadsDir,
			OutputDir:    filepath.Join(tmp, "library"),
			QueueTimeout: 5 * time.Second,
			StallTimeout: 5 * time.Second,
			PollInterval: 10 * time.Millisecond,
		},
	}
	// Force the rejecting peer first to exercise fallback.
	cands := res.Candidates
	if cands[0].Username != "bad" {
		cands[0], cands[1] = cands[1], cands[0]
	}
	dest, cands, err := d.Download(ctx, track, cands, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	want := filepath.Join(tmp, "library", "Radiohead", "OK Computer", "Radiohead - Paranoid Android.flac")
	if dest != want {
		t.Errorf("dest = %s, want %s", dest, want)
	}
	if st, err := os.Stat(dest); err != nil || st.Size() != 222 {
		t.Errorf("library file: %v %v", st, err)
	}
	if cands[0].Failed == "" || !strings.Contains(cands[0].Failed, "Rejected") {
		t.Errorf("first candidate should record rejection, got %q", cands[0].Failed)
	}
	// The source directory in downloads is pruned after import.
	if entries, _ := os.ReadDir(fake.downloadsDir); len(entries) != 0 {
		t.Errorf("downloads dir not pruned: %v", entries)
	}
}

func TestOverwhelmedPeerCooldown(t *testing.T) {
	tmp := t.TempDir()
	fake := &fakeSlskd{t: t, downloadsDir: filepath.Join(tmp, "downloads"), transfers: map[string][]slskd.Transfer{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	d := &Downloader{
		Client: slskd.New(srv.URL, ""),
		Config: DownloadConfig{
			DownloadsDir: fake.downloadsDir, OutputDir: filepath.Join(tmp, "library"),
			QueueTimeout: 5 * time.Second, StallTimeout: 5 * time.Second,
			PollInterval: 10 * time.Millisecond, PerPeer: 1, PeerCooldown: time.Minute,
		},
	}
	for i, title := range []string{"One", "Two"} {
		cands := []results.Candidate{
			{Username: "busy", Filename: `@@b\Artist\Album\0` + title + `.flac`, Size: 10, Ext: "flac"},
			{Username: "good", Filename: `@@g\Artist\Album\` + title + `.flac`, Size: int64(20 + i), Ext: "flac"},
		}
		if _, _, err := d.Download(context.Background(), tracks.Track{Artist: "Artist", Title: title}, cands, nil); err != nil {
			t.Fatalf("%s: %v", title, err)
		}
	}
	if n := fake.enqueued["busy"]; n != 1 {
		t.Errorf("overwhelmed peer should be skipped after first rejection, got %d enqueues", n)
	}
}

// TestSkipQueued: a download stuck in a peer's queue reports when it will give
// up, and SkipQueued moves it to the next candidate at once.
func TestSkipQueued(t *testing.T) {
	tmp := t.TempDir()
	fake := &fakeSlskd{t: t, downloadsDir: filepath.Join(tmp, "downloads"), transfers: map[string][]slskd.Transfer{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	d := &Downloader{
		Client: slskd.New(srv.URL, ""),
		Config: DownloadConfig{
			DownloadsDir: fake.downloadsDir, OutputDir: filepath.Join(tmp, "library"),
			QueueTimeout: time.Hour, StallTimeout: time.Hour, PollInterval: 10 * time.Millisecond, PerPeer: 1,
		},
	}
	if n := d.SkipQueued(); n != 0 {
		t.Fatalf("nothing running, skipped %d", n)
	}
	cands := []results.Candidate{
		{Username: "slow", Filename: `@@s\Artist\Album\Song.flac`, Size: 10, Ext: "flac"},
		{Username: "good", Filename: `@@g\Artist\Album\Song.flac`, Size: 20, Ext: "flac"},
	}
	queued := make(chan Progress, 1)
	type result struct {
		cands []results.Candidate
		err   error
	}
	done := make(chan result, 1)
	go func() {
		_, cs, err := d.Download(context.Background(), tracks.Track{Artist: "Artist", Title: "Song"}, cands, func(p Progress) {
			if p.Stage == StageQueued {
				select {
				case queued <- p:
				default:
				}
			}
		})
		done <- result{cs, err}
	}()

	var p Progress
	select {
	case p = <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("never queued")
	}
	if p.Peer != "slow" || time.Until(p.GiveUpAt) < 59*time.Minute {
		t.Errorf("queued progress: %+v", p)
	}
	if n := d.SkipQueued("other - track"); n != 0 {
		t.Errorf("skipped %d downloads of another track", n)
	}
	if n := d.SkipQueued(tracks.Track{Artist: "Artist", Title: "Song"}.Key()); n != 1 {
		t.Errorf("skipped %d, want 1", n)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.cands[0].Failed != errSkipped.Error() {
			t.Errorf("slow candidate: %+v", r.cands[0])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download did not move on after the skip")
	}
}

// TestPause: a download cancelled with ErrPaused cancels its transfer in slskd
// and keeps the candidate untried; a plain cancel leaves the transfer alone.
func TestPause(t *testing.T) {
	for _, pause := range []bool{true, false} {
		tmp := t.TempDir()
		fake := &fakeSlskd{t: t, downloadsDir: filepath.Join(tmp, "downloads"), transfers: map[string][]slskd.Transfer{}}
		srv := httptest.NewServer(fake)
		d := &Downloader{
			Client: slskd.New(srv.URL, ""),
			Config: DownloadConfig{
				DownloadsDir: fake.downloadsDir, OutputDir: filepath.Join(tmp, "library"),
				QueueTimeout: time.Hour, StallTimeout: time.Hour, PollInterval: 10 * time.Millisecond, PerPeer: 1,
			},
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		queued := make(chan struct{}, 1)
		done := make(chan error, 1)
		var cands []results.Candidate
		go func() {
			var err error
			_, cands, err = d.Download(ctx, tracks.Track{Artist: "Artist", Title: "Song"},
				[]results.Candidate{{Username: "slow", Filename: `@@s\Artist\Album\Song.flac`, Size: 10, Ext: "flac"}},
				func(p Progress) {
					if p.Stage == StageQueued {
						select {
						case queued <- struct{}{}:
						default:
						}
					}
				})
			done <- err
		}()
		select {
		case <-queued:
		case <-time.After(5 * time.Second):
			t.Fatal("never queued")
		}
		if pause {
			cancel(ErrPaused)
		} else {
			cancel(nil)
		}
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("pause %v: err %v", pause, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("download did not stop")
		}
		if cands[0].Failed != "" {
			t.Errorf("pause %v: candidate marked failed: %q", pause, cands[0].Failed)
		}
		fake.mu.Lock()
		deleted := len(fake.deleted)
		fake.mu.Unlock()
		if pause && deleted == 0 {
			t.Error("pause did not cancel the transfer in slskd")
		}
		if !pause && deleted != 0 {
			t.Errorf("plain cancel removed the transfer: %v", fake.deleted)
		}
		srv.Close()
	}
}

func TestDestination(t *testing.T) {
	tr := tracks.Track{Artist: "Sunn O)));Boris", Title: "Etna", Album: "Altar"}
	nested := &Downloader{Config: DownloadConfig{OutputDir: "out"}}
	if got := nested.Destination(tr, "flac"); got != filepath.Join("out", "Sunn O)))", "Altar", "Sunn O))) - Etna.flac") {
		t.Errorf("nested: %s", got)
	}
	flat := &Downloader{Config: DownloadConfig{OutputDir: "out", Flat: true}}
	if got := flat.Destination(tr, "mp3"); got != filepath.Join("out", "Sunn O))) - Etna.mp3") {
		t.Errorf("flat: %s", got)
	}
}

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"Spider-Man: Into the Spider-Verse": "Spider-Man - Into the Spider-Verse",
		"F*CK LOVE 3: OVER YOU":             "F_CK LOVE 3 - OVER YOU",
		"AC/DC":                             "AC_DC",
		"...hidden.":                        "hidden",
	}
	for in, want := range cases {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}
