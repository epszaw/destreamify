package soulseek

import (
	"slices"
	"testing"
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
