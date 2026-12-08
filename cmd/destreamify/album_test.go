package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
)

// albumSlskd serves one FLAC album folder at "flacpeer" (with an MP3 copy of
// one track, a cover and an nfo) and two MP3 tracks of it at "mp3peer", for any
// search. Downloads complete at once.
func albumSlskd(t *testing.T, downloads string) (srv *httptest.Server, searches func() []string, enqueued func() map[string][]string) {
	var mu sync.Mutex
	var texts []string
	queued := map[string][]string{}
	transfers := map[string][]slskd.Transfer{}
	const dir = `@@f\Music\GZA\Liquid Swords (1995) [FLAC]\`
	responses := []slskd.SearchResponse{
		{Username: "mp3peer", HasFreeUploadSlot: true, Files: []slskd.File{
			{Filename: `@@m\GZA - Liquid Swords\02 - Duel of the Iron Mic.mp3`, Size: 30, BitRate: 320, Length: 244, Extension: "mp3"},
			{Filename: `@@m\GZA - Liquid Swords\04 - 4th Chamber.mp3`, Size: 31, BitRate: 320, Length: 276, Extension: "mp3"},
		}},
		{Username: "flacpeer", HasFreeUploadSlot: true, Files: []slskd.File{
			{Filename: dir + `01 Liquid Swords.flac`, Size: 41, Length: 272, Extension: "flac"},
			{Filename: dir + `02 Duel of the Iron Mic.flac`, Size: 42, Length: 244, Extension: "flac"},
			{Filename: dir + `03 Living in the World Today.flac`, Size: 43, Length: 263, Extension: "flac"},
			{Filename: dir + `04 4th Chamber.flac`, Size: 44, Length: 276, Extension: "flac"},
			{Filename: dir + `04 4th Chamber.mp3`, Size: 45, BitRate: 320, Length: 276, Extension: "mp3"},
			{Filename: dir + `cover.jpg`, Size: 46},
			{Filename: dir + `album.nfo`, Size: 47},
		}},
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			texts = append(texts, req["searchText"].(string))
			_ = enc.Encode(map[string]any{"id": req["id"]})
		case strings.HasSuffix(p, "/responses"):
			_ = enc.Encode(responses)
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/searches/"):
			_ = enc.Encode(map[string]any{"isComplete": true})
		case r.Method == http.MethodDelete:
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/transfers/downloads/"):
			user := strings.TrimPrefix(p, "/transfers/downloads/")
			var files []slskd.EnqueueFile
			_ = json.NewDecoder(r.Body).Decode(&files)
			var names []string
			for _, f := range files {
				remote := strings.ReplaceAll(f.Filename, `\`, "/")
				names = append(names, filepath.Base(remote))
				d := filepath.Join(downloads, filepath.Base(filepath.Dir(remote)))
				_ = os.MkdirAll(d, 0o755)
				_ = os.WriteFile(filepath.Join(d, filepath.Base(remote)), make([]byte, f.Size), 0o644)
				transfers[user] = append(transfers[user], slskd.Transfer{ID: f.Filename, Filename: f.Filename, Size: f.Size, BytesTransferred: f.Size, State: "Completed, Succeeded"})
			}
			queued[user] = append(queued[user], strings.Join(names, "|"))
			w.WriteHeader(http.StatusCreated)
			_ = enc.Encode(map[string]any{"enqueued": files})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/transfers/downloads/"):
			ts := transfers[strings.TrimPrefix(p, "/transfers/downloads/")]
			if len(ts) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = enc.Encode(map[string]any{"directories": []any{map[string]any{"files": ts}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	searches = func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(texts) }
	enqueued = func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		out := map[string][]string{}
		for k, v := range queued {
			out[k] = slices.Clone(v)
		}
		return out
	}
	return srv, searches, enqueued
}

// TestAlbumThreshold: three tracks of one album are found in one album search
// and the whole FLAC folder is queued at its peer in one request; the track
// the folder lacks is searched alone.
func TestAlbumThreshold(t *testing.T) {
	tmp := t.TempDir()
	downloads := filepath.Join(tmp, "downloads")
	srv, searches, enqueued := albumSlskd(t, downloads)
	defer srv.Close()

	csv := filepath.Join(tmp, "p.csv")
	_ = os.WriteFile(csv, []byte(`artist,title,album,duration
GZA,Duel of the Iron Mic,Liquid Swords,4:04
GZA; RZA; Ghostface Killah; Killah Priest,4th Chamber,Liquid Swords,4:36
GZA,Living in the World Today,Liquid Swords,4:23
GZA,Shadowboxin',Liquid Swords,4:19
Nas,N.Y. State of Mind,Illmatic,4:54
`), 0o644)
	g := &globalFlags{slskdURL: srv.URL, state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: 0.85}
	o := runOptions{
		csvs: []string{csv}, logsFile: filepath.Join(tmp, "logs.txt"), slskdDownloads: downloads, output: filepath.Join(tmp, "lib"),
		searchWorkers: 2, downloadWorkers: 2, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
		albumThreshold: 3,
	}
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}

	// One album search finds all three; only the rest is searched per track.
	ss := searches()
	if !slices.Contains(ss, "gza liquid swords") || slices.Contains(ss, "liquid swords") {
		t.Errorf("album searches: %q", ss) // the album-only fallback is not needed
	}
	for _, s := range ss {
		if strings.Contains(s, "duel") || strings.Contains(s, "chamber") || strings.Contains(s, "living") {
			t.Errorf("track of the album folder searched alone: %q", s)
		}
	}
	q := enqueued()
	if len(q["mp3peer"]) != 0 {
		t.Errorf("mp3 peer used: %v", q)
	}
	want := "01 Liquid Swords.flac|02 Duel of the Iron Mic.flac|03 Living in the World Today.flac|04 4th Chamber.flac|cover.jpg"
	if len(q["flacpeer"]) != 1 || q["flacpeer"][0] != want {
		t.Errorf("flac peer enqueues = %q, want one request %q", q["flacpeer"], want)
	}

	album := filepath.Join(tmp, "lib", "GZA", "Liquid Swords")
	entries, _ := os.ReadDir(album)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, "|") != want {
		t.Errorf("album folder = %q, want %q", got, want)
	}

	store, _ := results.Open(g.state)
	status := map[string]results.Status{}
	store.View(func(f *results.File) {
		for _, r := range f.Results {
			status[r.Track.Title] = r.Status
		}
	})
	for _, title := range []string{"Duel of the Iron Mic", "4th Chamber", "Living in the World Today"} {
		if status[title] != results.Downloaded {
			t.Errorf("%s: %s", title, status[title])
		}
	}
	if status["Shadowboxin'"] != results.Missing || status["N.Y. State of Mind"] != results.Missing {
		t.Errorf("statuses: %v", status)
	}
}

// TestAlbumThresholdNoFolder: no folder holds enough tracks, so every track
// is searched and downloaded on its own.
func TestAlbumThresholdNoFolder(t *testing.T) {
	tmp := t.TempDir()
	downloads := filepath.Join(tmp, "downloads")
	srv, searches, enqueued := albumSlskd(t, downloads)
	defer srv.Close()

	csv := filepath.Join(tmp, "p.csv")
	_ = os.WriteFile(csv, []byte(`artist,title,album,duration
GZA,Duel of the Iron Mic,Liquid Swords,4:04
GZA,4th Chamber,Liquid Swords,4:36
GZA,Living in the World Today,Liquid Swords,4:23
GZA,Shadowboxin',Liquid Swords,4:19
`), 0o644)
	g := &globalFlags{slskdURL: srv.URL, state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: 0.85}
	o := runOptions{
		csvs: []string{csv}, logsFile: filepath.Join(tmp, "logs.txt"), slskdDownloads: downloads, output: filepath.Join(tmp, "lib"),
		searchWorkers: 2, downloadWorkers: 2, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
		albumThreshold: 4,
	}
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	if ss := searches(); !slices.Contains(ss, "liquid swords") || !slices.Contains(ss, "gza duel of the iron mic") {
		t.Errorf("searches: %q", ss) // both album queries, then per track
	}
	for _, e := range enqueued()["flacpeer"] {
		if strings.Contains(e, "|") {
			t.Errorf("folder enqueued: %q", e)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "lib", "GZA", "Liquid Swords", "GZA - 4th Chamber.flac")); err != nil {
		t.Errorf("per-track download: %v", err)
	}
}

func TestAlbumGroups(t *testing.T) {
	mk := func(artist, album string, p plan) item {
		return item{track: tracks.Track{Artist: artist, Title: "x", Album: album}, plan: p}
	}
	items := []item{
		mk("GZA", "Liquid Swords", planSearch),
		mk("Nas", "Illmatic", planSearch),
		mk("GZA; RZA", "Liquid Swords (Remastered)", planSearch),
		mk("gza", "liquid swords", planSkip), // downloaded already
		mk("GZA", "Liquid Swords", planSearch),
		mk("Nas", "", planSearch),
		mk("Nas", "", planSearch),
	}
	if g := albumGroups(items, 0); g != nil {
		t.Errorf("off: %v", g)
	}
	if g := albumGroups(items, 3); len(g) != 1 || !slices.Equal(g[0], []int{0, 2, 4}) {
		t.Errorf("groups = %v", g)
	}
	if g := albumGroups(items, 4); len(g) != 0 {
		t.Errorf("groups = %v", g)
	}
}
