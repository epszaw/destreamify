package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"destreamify/internal/pipeline"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
	"destreamify/internal/tui"
)

// TestRunEndToEnd: one track is found and downloaded, one is not found.
func TestRunEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	downloads := filepath.Join(tmp, "data", "slskd", "downloads") // created by run

	srv, counts := fakeSlskd(t, downloads)
	defer srv.Close()

	csv := filepath.Join(tmp, "p.csv")
	_ = os.WriteFile(csv, []byte("artist,title,album,duration\nRadiohead,Paranoid Android,OK Computer,6:23\nNobody,Zzzz Qqqq,,\n"), 0o644)

	g := &globalFlags{slskdURL: srv.URL, state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: 0.85}
	o := runOptions{
		csvs: []string{csv}, logsFile: filepath.Join(tmp, "logs.txt"), slskdDownloads: downloads, output: filepath.Join(tmp, "lib"),
		searchWorkers: 2, downloadWorkers: 2, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
	}
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "lib", "Radiohead", "OK Computer", "Radiohead - Paranoid Android.flac")); err != nil {
		t.Errorf("not imported: %v", err)
	}
	store, _ := results.Open(g.state)
	got := map[string]results.Status{}
	store.View(func(f *results.File) {
		for _, r := range f.Results {
			got[r.Track.Title] = r.Status
		}
	})
	if got["Paranoid Android"] != results.Downloaded || got["Zzzz Qqqq"] != results.Missing {
		t.Errorf("statuses: %v", got)
	}

	// Another --output: without --force the track counts as already downloaded.
	lib2 := filepath.Join(tmp, "lib2", "Radiohead", "OK Computer", "Radiohead - Paranoid Android.flac")
	o.output = filepath.Join(tmp, "lib2")
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lib2); !os.IsNotExist(err) || counts().enqueued != 1 {
		t.Fatalf("downloaded again without --force (enqueued %d)", counts().enqueued)
	}
	// --force downloads it again from the stored candidates, without a search.
	o.force = true
	searches := counts().searches
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lib2); err != nil || counts().enqueued != 2 {
		t.Errorf("--force did not download into the new --output (enqueued %d): %v", counts().enqueued, err)
	}
	if counts().searches != searches {
		t.Errorf("--force searched again: %d -> %d", searches, counts().searches)
	}
	store, _ = results.Open(g.state)
	store.View(func(f *results.File) {
		for _, r := range f.Results {
			if r.Track.Title == "Paranoid Android" && (r.Status != results.Downloaded || !strings.HasPrefix(r.File, o.output)) {
				t.Errorf("state after --force: %+v", r)
			}
		}
	})
}

func TestPrepareSlskdDownloadsMismatch(t *testing.T) {
	// slskd answers with an empty listing: it writes somewhere else.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "downloads", "files": []any{}})
	}))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "missing", "downloads")
	err := prepareSlskdDownloads(context.Background(), slskd.New(srv.URL, ""), dir)
	if !errors.Is(err, errStaleMount) || !strings.Contains(err.Error(), "--force-recreate") {
		t.Fatalf("want mount error, got %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("probe file left behind: %v", entries)
	}
}

func TestPrepareSlskdDownloadsValidationError(t *testing.T) {
	// slskd returns 500 when its incomplete/downloads dir vanished.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`"A validation error has occurred."`))
	}))
	defer srv.Close()
	err := prepareSlskdDownloads(context.Background(), slskd.New(srv.URL, ""), filepath.Join(t.TempDir(), "d"))
	if !errors.Is(err, errStaleMount) {
		t.Fatalf("want stale mount error, got %v", err)
	}
}

func TestReadInput(t *testing.T) {
	tmp := t.TempDir()
	csv := filepath.Join(tmp, "p.csv")
	lib := filepath.Join(tmp, "YourLibrary.json")
	_ = os.WriteFile(csv, []byte("artist,title\nRadiohead,Paranoid Android\n"), 0o644)
	_ = os.WriteFile(lib, []byte(`{"tracks":[{"artist":"Kevin MacLeod","album":"","track":"Sneaky Snitch"}]}`), 0o644)

	ts, err := readInput(runOptions{csvs: []string{csv}, spotify: []string{lib}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].Playlist != "p" || ts[1].Playlist != "Liked Songs" {
		t.Errorf("unexpected %+v", ts)
	}
	if _, err := readInput(runOptions{spotify: []string{csv}}); err == nil {
		t.Error("a CSV passed as --spotify should fail")
	}
}

type fakeCounts struct{ searches, enqueued int }

// fakeSlskd serves the slskd API: every search finds "Radiohead - Paranoid
// Android" and every download completes at once.
func fakeSlskd(t *testing.T, downloads string) (*httptest.Server, func() fakeCounts) {
	var mu sync.Mutex
	transfers := map[string][]slskd.Transfer{}
	var n fakeCounts
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/v0")
		enc := json.NewEncoder(w)
		switch {
		case p == "/files/downloads/directories":
			var files []map[string]string
			entries, _ := os.ReadDir(downloads)
			for _, e := range entries {
				if !e.IsDir() {
					files = append(files, map[string]string{"name": e.Name()})
				}
			}
			_ = enc.Encode(map[string]any{"name": "downloads", "files": files})
		case p == "/server":
			_ = enc.Encode(map[string]any{"state": "Connected, LoggedIn", "isConnected": true, "isLoggedIn": true})
		case r.Method == http.MethodPost && p == "/searches":
			n.searches++
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = enc.Encode(map[string]any{"id": req["id"], "searchText": req["searchText"]})
		case strings.HasSuffix(p, "/responses"):
			_ = enc.Encode([]slskd.SearchResponse{{Username: "peer", HasFreeUploadSlot: true, Files: []slskd.File{
				{Filename: `@@p\Radiohead\OK Computer\02 Paranoid Android.flac`, Size: 64, Length: 383, Extension: "flac"},
			}}})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/searches/"):
			_ = enc.Encode(map[string]any{"isComplete": true})
		case r.Method == http.MethodDelete:
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/transfers/downloads/"):
			var files []slskd.EnqueueFile
			_ = json.NewDecoder(r.Body).Decode(&files)
			n.enqueued++
			for _, f := range files {
				dir := filepath.Join(downloads, "OK Computer")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "02 Paranoid Android.flac"), make([]byte, f.Size), 0o644)
				transfers["peer"] = append(transfers["peer"], slskd.Transfer{ID: "1", Filename: f.Filename, Size: f.Size, BytesTransferred: f.Size, State: "Completed, Succeeded"})
			}
			w.WriteHeader(http.StatusCreated)
			_ = enc.Encode(map[string]any{"enqueued": files})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/transfers/downloads/"):
			ts := transfers["peer"]
			if len(ts) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = enc.Encode(map[string]any{"directories": []any{map[string]any{"files": ts}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})), func() fakeCounts { mu.Lock(); defer mu.Unlock(); return n }
}

// interactiveRunner builds a runner in the interactive mode (queues stay open)
// over a fake slskd; finished waits for the next Finished and returns the last
// row update before it.
func interactiveRunner(t *testing.T, auto float64, input []tracks.Track) (r *runner, finished func() tui.Update, counts func() fakeCounts) {
	tmp := t.TempDir()
	srv, counts := fakeSlskd(t, filepath.Join(tmp, "downloads"))
	t.Cleanup(srv.Close)
	g := &globalFlags{slskdURL: srv.URL, state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: auto}
	o := runOptions{
		slskdDownloads: filepath.Join(tmp, "downloads"), output: filepath.Join(tmp, "lib"),
		searchWorkers: 2, downloadWorkers: 2, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
	}
	formats, _ := g.formats()
	store, err := results.Open(g.state)
	if err != nil {
		t.Fatal(err)
	}
	r = newRunner(g, o, formats, store, log.New(io.Discard, "", 0), g.client())
	if err := r.prepare(input); err != nil {
		t.Fatal(err)
	}
	msgs := make(chan any, 100)
	r.send = func(m any) { msgs <- m }
	r.keepOpen = true
	finished = func() tui.Update {
		t.Helper()
		var last tui.Update
		for {
			select {
			case m := <-msgs:
				switch m := m.(type) {
				case tui.Update:
					last = m
				case tui.Finished:
					if m.Interrupted {
						t.Fatal("interrupted")
					}
					return last
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no Finished")
			}
		}
	}
	return r, finished, counts
}

// TestRetry: in the interactive mode the queues stay open after the work is
// done, and retried rows are searched again.
func TestRetry(t *testing.T) {
	r, finished, counts := interactiveRunner(t, 0.85, []tracks.Track{{Artist: "Nobody", Title: "Zzzz Qqqq"}})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { r.work(ctx); close(stopped) }()

	if u := finished(); u.Phase != tui.NotFound {
		t.Fatalf("first pass: %+v", u)
	}
	first := counts().searches
	r.retry(ctx, []int{0})
	if u := finished(); u.Phase != tui.NotFound || counts().searches <= first {
		t.Fatalf("retry: %+v, searches %d -> %d", u, first, counts().searches)
	}
	select {
	case <-stopped:
		t.Fatal("work returned before ctx was cancelled")
	default:
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("work did not stop after cancel")
	}
	r.retry(ctx, []int{0}) // after cancel: ignored, must not panic
}

// TestIncludeReview: enter on an uncertain match downloads it from its stored
// candidates, without turning on downloading later uncertain matches.
func TestIncludeReview(t *testing.T) {
	// auto 0.95: the exact file (score 0.9 without a duration) is only "review".
	r, finished, counts := interactiveRunner(t, 0.95, []tracks.Track{{Artist: "Radiohead", Title: "Paranoid Android"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.work(ctx)

	if u := finished(); u.Phase != tui.Review {
		t.Fatalf("first pass: %+v", u)
	}
	searches := counts().searches
	r.includeReview(ctx, []int{0})
	if u := finished(); u.Phase != tui.Done {
		t.Fatalf("after enter: %+v", u)
	}
	if counts().searches != searches || counts().enqueued != 1 {
		t.Errorf("want a download without a search: %+v", counts())
	}
	if r.withReview.Load() {
		t.Error("only the selected row should be downloaded, not later uncertain matches")
	}
}

func TestProgressUpdateCountdown(t *testing.T) {
	p := pipeline.Progress{Stage: pipeline.StageQueued, Peer: "Ransome", Attempt: 1, Candidates: 10,
		QueuePlace: 4, GiveUpAt: time.Now().Add(7*time.Minute + 12*time.Second)}
	u := progressUpdate(0, p)
	if !u.Queued || u.Note != "queued at Ransome (1/10), #4 · next peer in 7:12" {
		t.Errorf("note %q queued %v", u.Note, u.Queued)
	}
	p.Attempt, p.Candidates, p.QueuePlace = 1, 1, 0
	p.GiveUpAt = time.Now().Add(-time.Second)
	if u := progressUpdate(0, p); u.Note != "queued at Ransome · give up in 0:00" {
		t.Errorf("last candidate: %q", u.Note)
	}
}

func TestPlaylists(t *testing.T) {
	input := []tracks.Track{
		{Artist: "A", Title: "1", Playlist: "Liked Songs"},
		{Artist: "B", Title: "2", Playlist: "CC Rock"},
		{Artist: "C", Title: "3", Playlist: "Liked Songs"},
		{Artist: "D", Title: "4", Playlist: "CC Focus"},
	}
	pls := playlists(input)
	if len(pls) != 3 || pls[0] != (tui.Playlist{Name: "Liked Songs", Tracks: 2}) || pls[2].Name != "CC Focus" {
		t.Fatalf("playlists: %+v", pls)
	}
	got := keepPlaylists(input, pls, []bool{true, false, true})
	if len(got) != 3 || got[0].Title != "1" || got[1].Title != "3" || got[2].Title != "4" {
		t.Errorf("kept: %+v", got)
	}
}

// TestPauseResume: P parks queued rows when a worker takes them and stops
// running ones; R queues them again, as a search or a download with the
// candidates that are left.
func TestPauseResume(t *testing.T) {
	r, _, _ := interactiveRunner(t, 0.85, []tracks.Track{{Artist: "A", Title: "1"}, {Artist: "B", Title: "2"}, {Artist: "C", Title: "3"}})
	var ups []tui.Update
	r.send = func(m any) {
		if u, ok := m.(tui.Update); ok {
			ups = append(ups, u)
		}
	}
	last := func() tui.Update { return ups[len(ups)-1] }
	r.searchQ, r.dlQ = make(chan int, 3), make(chan dlJob, 3)
	ctx := context.Background()

	// Row 0 waits in the search queue: shown as paused at once, parked when taken.
	r.queueSearch(0)
	<-r.searchQ
	r.pause([]int{0, 2}) // row 2 is not queued: ignored
	if len(ups) != 1 || last() != (tui.Update{Row: 0, Phase: tui.Paused, Note: "paused"}) {
		t.Fatalf("pause queued row: %+v", ups)
	}
	if _, ok := r.begin(ctx, dlJob{row: 0}); ok {
		t.Fatal("a paused row must not start")
	}
	r.resume([]int{0})
	if i := <-r.searchQ; i != 0 || last().Phase != tui.Waiting || r.pending != 1 {
		t.Errorf("resume parked search: row %d, %+v, pending %d", i, last(), r.pending)
	}

	// Row 1 is downloading: P cancels its job, finish parks what is left.
	cands := []results.Candidate{{Username: "u", Filename: "f", Size: 1, Ext: "flac", BitRate: 0}}
	r.queueDownload(dlJob{row: 1, cands: cands})
	j := <-r.dlQ
	jctx, ok := r.begin(ctx, j)
	if !ok {
		t.Fatal("begin")
	}
	r.pause([]int{1})
	if !errors.Is(context.Cause(jctx), pipeline.ErrPaused) {
		t.Fatalf("job context: %v", context.Cause(jctx))
	}
	if !r.finish(ctx, jctx, j, false) || last().Phase != tui.Paused {
		t.Fatalf("finish after pause: %+v", last())
	}
	r.resume([]int{1})
	if j := <-r.dlQ; j.row != 1 || len(j.cands) != 1 || last().Phase != tui.Found {
		t.Errorf("resume parked download: %+v, %+v", j, last())
	}

	// R before the stopped job finishes: finish queues it again itself.
	jctx, _ = r.begin(ctx, dlJob{row: 1, cands: cands})
	r.pause([]int{1})
	r.resume([]int{1})
	r.finish(ctx, jctx, dlJob{row: 1, cands: cands}, false)
	if j := <-r.dlQ; j.row != 1 || r.paused[1] {
		t.Errorf("resumed while stopping: %+v, paused %v", j, r.paused[1])
	}

	// P too late: the job got done, and the row is not left paused.
	jctx, _ = r.begin(ctx, dlJob{row: 1, cands: cands})
	r.mu.Lock()
	r.paused[1] = true // as if P came while the job finished
	r.mu.Unlock()
	if r.finish(ctx, jctx, dlJob{row: 1}, false) || r.paused[1] || r.live[1] {
		t.Errorf("late pause: paused %v, live %v", r.paused[1], r.live[1])
	}
}
