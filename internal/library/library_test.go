package library

import (
	"path/filepath"
	"testing"

	"destreamify/internal/tracks"
)

func TestDestination(t *testing.T) {
	tr := tracks.Track{Artist: "Sunn O)));Boris", Title: "Etna", Album: "Altar"}
	nested := &Library{Dir: "out"}
	if got := nested.Destination(tr, "flac"); got != filepath.Join("out", "Sunn O)))", "Altar", "Sunn O))) - Etna.flac") {
		t.Errorf("nested: %s", got)
	}
	flat := &Library{Dir: "out", Flat: true}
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

func TestAlbumDir(t *testing.T) {
	tr := tracks.Track{Artist: "GZA; RZA", Title: "4th Chamber", Album: "Liquid Swords: Chess Box"}
	nested := &Library{Dir: "out"}
	if got := nested.AlbumDir(tr); got != filepath.Join("out", "GZA", "Liquid Swords - Chess Box") {
		t.Errorf("AlbumDir = %s", got)
	}
	flat := &Library{Dir: "out", Flat: true}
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
		if got := SanitizeFile(in); got != want {
			t.Errorf("SanitizeFile(%q) = %q, want %q", in, got, want)
		}
	}
}
