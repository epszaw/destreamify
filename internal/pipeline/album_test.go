package pipeline

import (
	"path/filepath"
	"slices"
	"testing"

	"destreamify/internal/results"
	"destreamify/internal/tracks"
)

func TestAlbumQueries(t *testing.T) {
	for _, c := range []struct {
		artist, album string
		want          []string
	}{
		{"GZA; RZA", "Liquid Swords (Remastered)", []string{"gza liquid swords", "liquid swords"}},
		{"Nas", "Illmatic", []string{"nas illmatic", "illmatic"}},
		{"Deltron 3030", "3030", []string{"deltron 3030 3030"}}, // too short alone
		{"Nas", "", nil},
	} {
		if got := AlbumQueries(c.artist, c.album); !slices.Equal(got, c.want) {
			t.Errorf("AlbumQueries(%q, %q) = %q, want %q", c.artist, c.album, got, c.want)
		}
	}
}

func TestAlbumImportPaths(t *testing.T) {
	tr := tracks.Track{Artist: "GZA; RZA", Title: "4th Chamber", Album: "Liquid Swords: Chess Box"}
	nested := &Downloader{Config: DownloadConfig{OutputDir: "out"}}
	if got := nested.AlbumDir(tr); got != filepath.Join("out", "GZA", "Liquid Swords - Chess Box") {
		t.Errorf("AlbumDir = %s", got)
	}
	flat := &Downloader{Config: DownloadConfig{OutputDir: "out", Flat: true}}
	if got := flat.AlbumDir(tr); got != filepath.Join("out", "GZA - Liquid Swords - Chess Box") {
		t.Errorf("flat AlbumDir = %s", got)
	}
	for in, want := range map[string]string{
		"04 4th Chamber.flac":   "04 4th Chamber.flac",
		"What?.mp3":             "What_.mp3",
		"cover":                 "cover",
		"Track. ":               "Track",
		string(make([]rune, 0)): "_",
	} {
		if got := sanitizeFile(in); got != want {
			t.Errorf("sanitizeFile(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRankPrefersAlbumFile(t *testing.T) {
	cands := []results.Candidate{
		{Username: "a", Ext: "flac", Score: 0.95, FreeSlot: true},
		{Username: "b", Ext: "mp3", BitRate: 320, Score: 0.9, AlbumFile: true},
		{Username: "c", Ext: "flac", Score: 0.5, AlbumFile: true}, // not a confident match
	}
	Rank(cands, Formats{"flac", "mp3"}, 0.85)
	if cands[0].Username != "b" || cands[1].Username != "a" {
		t.Errorf("order = %s %s %s", cands[0].Username, cands[1].Username, cands[2].Username)
	}
}
