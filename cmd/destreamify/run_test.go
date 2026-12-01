package main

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

	"destreamify/internal/results"
	"destreamify/internal/slskd"
)

// TestRunEndToEnd: one track is found and downloaded, one is not found.
func TestRunEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	downloads := filepath.Join(tmp, "data", "slskd", "downloads") // created by run

	var mu sync.Mutex
	transfers := map[string][]slskd.Transfer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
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
