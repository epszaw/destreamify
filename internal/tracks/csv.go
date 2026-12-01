// Package tracks reads the list of wanted tracks.
package tracks

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"destreamify/internal/match"
)

// Track is one wanted track, optionally belonging to a playlist.
type Track struct {
	Artist   string `json:"artist"`
	Title    string `json:"title"`
	Album    string `json:"album,omitempty"`
	Duration int    `json:"duration,omitempty"` // seconds
	Playlist string `json:"playlist,omitempty"`
}

// Key identifies the recording regardless of playlist; used for de-duplication.
func (t Track) Key() string {
	return match.Normalize(match.PrimaryArtist(t.Artist)) + "|" + match.Normalize(match.CleanTitle(t.Title))
}

// Want converts the track into matcher input.
func (t Track) Want() match.Want {
	return match.Want{Artist: t.Artist, Title: t.Title, Album: t.Album, Duration: t.Duration}
}

func (t Track) String() string { return t.Artist + " - " + t.Title }

// Header aliases, lowercase. Covers plain CSVs and Exportify exports.
var aliases = map[string][]string{
	"artist":      {"artist", "artists", "artist name", "artist name(s)", "artist_name"},
	"title":       {"title", "track", "track name", "name", "song", "track_name"},
	"album":       {"album", "album name", "album_name"},
	"duration":    {"duration", "length", "duration_s", "duration (s)"},
	"duration_ms": {"duration_ms", "duration (ms)", "track duration (ms)"},
	"playlist":    {"playlist", "playlist name"},
}

// ReadCSV reads tracks from a CSV file with a header row. Required columns:
// artist, title. Optional: album, duration (seconds or m:ss), duration_ms,
// playlist. When there is no playlist column the file name is used.
func ReadCSV(path string) ([]Track, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: reading header: %w", path, err)
	}
	col := map[string]int{}
	for i, h := range header {
		h = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF")))
		for field, names := range aliases {
			for _, n := range names {
				if h == n {
					if _, seen := col[field]; !seen {
						col[field] = i
					}
				}
			}
		}
	}
	if _, ok := col["artist"]; !ok {
		return nil, fmt.Errorf("%s: no artist column (header: %v)", path, header)
	}
	if _, ok := col["title"]; !ok {
		return nil, fmt.Errorf("%s: no title column (header: %v)", path, header)
	}

	defaultPlaylist := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	get := func(rec []string, field string) string {
		i, ok := col[field]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}

	var out []Track
	for line := 2; ; line++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		t := Track{
			Artist:   get(rec, "artist"),
			Title:    get(rec, "title"),
			Album:    get(rec, "album"),
			Playlist: get(rec, "playlist"),
		}
		if t.Artist == "" || t.Title == "" {
			continue
		}
		if t.Playlist == "" {
			t.Playlist = defaultPlaylist
		}
		if ms := get(rec, "duration_ms"); ms != "" {
			if v, err := strconv.Atoi(ms); err == nil {
				t.Duration = (v + 500) / 1000
			}
		} else if d := get(rec, "duration"); d != "" {
			t.Duration = parseDuration(d)
		}
		out = append(out, t)
	}
	return out, nil
}

// parseDuration accepts "245", "4:05" or "1:02:03".
func parseDuration(s string) int {
	total := 0
	for _, p := range strings.Split(s, ":") {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return 0
		}
		total = total*60 + v
	}
	return total
}
