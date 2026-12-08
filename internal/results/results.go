// Package results holds search/download state, persisted as a JSON file so
// runs can be interrupted and resumed.
package results

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"destreamify/internal/tracks"
)

// Status of a track.
type Status string

const (
	Pending    Status = "pending"
	Found      Status = "found"      // a candidate scored above the auto threshold
	Review     Status = "review"     // best candidate is plausible but uncertain
	Missing    Status = "missing"    // nothing usable found
	Error      Status = "error"      // search failed (network, slskd)
	Downloaded Status = "downloaded" // file is in the library
	Failed     Status = "failed"     // found, but every candidate failed to download
)

// Candidate is a remote file that may be the wanted track.
type Candidate struct {
	// Source is the download strategy the candidate came from (empty: soulseek,
	// for state written before there were others).
	Source      string  `json:"source,omitempty"`
	Username    string  `json:"username"`
	Filename    string  `json:"filename"`
	Size        int64   `json:"size"`
	Ext         string  `json:"ext"`
	BitRate     int     `json:"bitRate,omitempty"`
	BitDepth    int     `json:"bitDepth,omitempty"`
	SampleRate  int     `json:"sampleRate,omitempty"`
	Length      int     `json:"length,omitempty"`
	FreeSlot    bool    `json:"freeSlot"`
	QueueLength int64   `json:"queueLength"`
	UploadSpeed int64   `json:"uploadSpeed"`
	Score       float64 `json:"score"`
	Failed      string  `json:"failed,omitempty"` // reason, if a download attempt failed
	// AlbumFile: the file is part of an album folder downloaded as a whole; it
	// keeps its remote name and goes into the album's folder in the library.
	AlbumFile bool `json:"albumFile,omitempty"`
}

// Lossless reports whether the candidate is a lossless format.
func (c Candidate) Lossless() bool { return IsLossless(c.Ext) }

// IsLossless reports whether ext is a lossless audio format.
func IsLossless(ext string) bool {
	switch ext {
	case "flac", "wav", "aiff", "aif", "alac", "ape", "wv":
		return true
	}
	return false
}

// Result is the state of one track row.
type Result struct {
	Track      tracks.Track `json:"track"`
	Status     Status       `json:"status"`
	Queries    []string     `json:"queries,omitempty"`
	Candidates []Candidate  `json:"candidates,omitempty"`
	File       string       `json:"file,omitempty"`
	Error      string       `json:"error,omitempty"`
	SearchedAt *time.Time   `json:"searchedAt,omitempty"`
}

// Best returns the top-ranked candidate that has not failed, or nil.
func (r *Result) Best() *Candidate {
	for i := range r.Candidates {
		if r.Candidates[i].Failed == "" {
			return &r.Candidates[i]
		}
	}
	return nil
}

// File is the on-disk document.
type File struct {
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updatedAt"`
	Results   []Result  `json:"results"`
}

// Store is a concurrency-safe File bound to a path; every Update is saved.
type Store struct {
	mu   sync.Mutex
	path string
	f    *File
}

// Open loads path, or starts an empty document if it does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path, f: &File{Version: 1}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s.f); err != nil {
		return nil, err
	}
	return s, nil
}

// View runs fn with the document locked, read-only by convention.
func (s *Store) View(fn func(f *File)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.f)
}

// Update runs fn with the document locked and saves it atomically.
func (s *Store) Update(fn func(f *File)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.f)
	return s.save()
}

func (s *Store) save() error {
	s.f.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(s.f, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(s.path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
