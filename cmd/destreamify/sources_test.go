package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"destreamify/internal/results"
)

// fakeArchive serves archive.org with one CC item holding one Kevin MacLeod track.
func fakeArchive(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		switch {
		case r.URL.Path == "/advancedsearch.php":
			var docs []map[string]string
			if strings.Contains(r.URL.Query().Get("q"), "Kevin MacLeod") {
				docs = append(docs, map[string]string{"identifier": "kml"})
			}
			_ = enc.Encode(map[string]any{"response": map[string]any{"docs": docs}})
		case r.URL.Path == "/metadata/kml":
			_ = enc.Encode(map[string]any{
				"metadata": map[string]any{"title": "Royalty Free", "creator": "Kevin MacLeod"},
				"files":    []map[string]string{{"name": "Sneaky Snitch.mp3", "format": "VBR MP3", "size": "12", "length": "140", "title": "Sneaky Snitch"}},
			})
		case r.URL.Path == "/download/kml/Sneaky Snitch.mp3":
			_, _ = w.Write(make([]byte, 12))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// TestSources: Soulseek finds one track, the Internet Archive the other.
func TestSources(t *testing.T) {
	tmp := t.TempDir()
	downloads := filepath.Join(tmp, "data", "slskd", "downloads")
	slsk, _ := fakeSlskd(t, downloads)
	defer slsk.Close()
	ia := fakeArchive(t)
	defer ia.Close()
	archiveURL = ia.URL
	defer func() { archiveURL = "" }()

	csv := filepath.Join(tmp, "p.csv")
	_ = os.WriteFile(csv, []byte("artist,title,album,duration\nRadiohead,Paranoid Android,OK Computer,6:23\nKevin MacLeod,Sneaky Snitch,,2:20\n"), 0o644)
	g := &globalFlags{slskdURL: slsk.URL, state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: 0.85}
	o := runOptions{
		csvs: []string{csv}, logsFile: filepath.Join(tmp, "logs.txt"), slskdDownloads: downloads, output: filepath.Join(tmp, "lib"),
		searchWorkers: 2, downloadWorkers: 2, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
		sources: []string{"soulseek", "archive"},
	}
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join("Radiohead", "OK Computer", "Radiohead - Paranoid Android.flac"),
		filepath.Join("Kevin MacLeod", "Kevin MacLeod - Sneaky Snitch.mp3"),
	} {
		if _, err := os.Stat(filepath.Join(tmp, "lib", p)); err != nil {
			t.Errorf("not downloaded: %v", err)
		}
	}
	store, _ := results.Open(g.state)
	store.View(func(f *results.File) {
		for _, r := range f.Results {
			if r.Status != results.Downloaded {
				t.Errorf("%s: %s", r.Track.Title, r.Status)
			}
			if r.Track.Title == "Sneaky Snitch" && (len(r.Candidates) == 0 || r.Candidates[0].Source != "archive") {
				t.Errorf("sneaky snitch candidates: %+v", r.Candidates)
			}
		}
	})
}

// TestArchiveOnly: without soulseek in --sources slskd is not needed at all.
func TestArchiveOnly(t *testing.T) {
	tmp := t.TempDir()
	ia := fakeArchive(t)
	defer ia.Close()
	archiveURL = ia.URL
	defer func() { archiveURL = "" }()

	csv := filepath.Join(tmp, "p.csv")
	_ = os.WriteFile(csv, []byte("artist,title\nKevin MacLeod,Sneaky Snitch\n"), 0o644)
	g := &globalFlags{slskdURL: "http://127.0.0.1:1", state: filepath.Join(tmp, "state.json"), format: "flac,mp3", minBitrate: 192, auto: 0.85}
	o := runOptions{
		csvs: []string{csv}, logsFile: filepath.Join(tmp, "logs.txt"), slskdDownloads: filepath.Join(tmp, "nowhere"), output: filepath.Join(tmp, "lib"),
		searchWorkers: 1, downloadWorkers: 1, perWindow: 1000, window: time.Second, searchTimeout: time.Second,
		reviewTh: 0.65, maxCands: 10, queueTimeout: 5 * time.Second, stallTimeout: 5 * time.Second, perPeer: 1,
		sources: []string{"archive"}, albumThreshold: 2,
	}
	if err := run(context.Background(), g, o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "lib", "Kevin MacLeod", "Kevin MacLeod - Sneaky Snitch.mp3")); err != nil {
		t.Error(err)
	}
}

func TestCheckSources(t *testing.T) {
	if n, err := checkSources(nil); err != nil || len(n) != 1 || n[0] != "soulseek" {
		t.Errorf("default: %v %v", n, err)
	}
	for _, bad := range [][]string{{"youtube"}, {"archive", "archive"}} {
		if _, err := checkSources(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
