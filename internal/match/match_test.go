package match

import (
	"reflect"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"Beyoncé":                "beyonce",
		"Don't Stop Me Now":      "dont stop me now",
		"Simon & Garfunkel":      "simon and garfunkel",
		"AC/DC":                  "ac dc",
		"  Ёлка — Прованс  ":     "елка прованс",
		"Sigur Rós - Hoppípolla": "sigur ros hoppipolla",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanTitle(t *testing.T) {
	cases := map[string]string{
		"Here Comes the Sun - Remastered 2009": "Here Comes the Sun",
		"Song (feat. Someone)":                 "Song",
		"Song [Official Video] (HD)":           "Song",
		"Song - Radio Edit":                    "Song",
		"Song (Live)":                          "Song (Live)",
		"Song - Live at Wembley":               "Song - Live at Wembley",
		"Let It Go - From \"Frozen\"":          "Let It Go",
		"Artist feat. Other - Title":           "Artist - Title",
		"Strobe (Original Mix)":                "Strobe",
		"Strobe (Extended Mix)":                "Strobe (Extended Mix)",
	}
	for in, want := range cases {
		if got := CleanTitle(in); got != want {
			t.Errorf("CleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQueries(t *testing.T) {
	got := Queries(Want{Artist: "Daft Punk; Pharrell Williams", Title: "Get Lucky (feat. Pharrell Williams) - Radio Edit", Album: "Random Access Memories"})
	want := []string{"daft punk get lucky", "pharrell williams get lucky", "get lucky", "daft punk random access memories"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Queries = %q, want %q", got, want)
	}
}

func TestQueriesFilteredArtist(t *testing.T) {
	// "weeknd" is dropped by the Soulseek server: co-artist and title-only must follow.
	got := Queries(Want{Artist: "The Weeknd;Daft Punk", Title: "Starboy", Album: "Starboy"})
	want := []string{"the weeknd starboy", "daft punk starboy", "starboy"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Queries = %q, want %q", got, want)
	}
}

func TestQueriesSubtitle(t *testing.T) {
	got := Queries(Want{
		Artist: "Post Malone;Swae Lee",
		Title:  "Sunflower - Spider-Man: Into the Spider-Verse",
		Album:  "Spider-Man: Into the Spider-Verse (Soundtrack From & Inspired by the Motion Picture)",
	})
	want := []string{
		"post malone sunflower spider man into the spider verse",
		"post malone sunflower",
		"swae lee sunflower",
		"sunflower",
		"post malone spider man into the spider verse",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Queries = %q, want %q", got, want)
	}
}

func TestRateSubtitle(t *testing.T) {
	w := Want{Artist: "Post Malone;Swae Lee", Title: "Sunflower - Spider-Man: Into the Spider-Verse", Duration: 158}
	for _, p := range []string{
		`@@x\Music\Post Malone\Hollywood's Bleeding\17 - Sunflower.flac`,
		`@@x\OST\Spider-Man Into the Spider-Verse\03 Post Malone & Swae Lee - Sunflower (Spider-Man Into the Spider-Verse).mp3`,
	} {
		if s := Rate(w, p, 158); s.Total < 0.85 {
			t.Errorf("%s: %+v", p, s)
		}
	}
}

func TestParsePath(t *testing.T) {
	p := ParsePath(`@@abcde\Music\Radiohead\1997 - OK Computer\02 - Paranoid Android.flac`)
	if p.Ext != "flac" || p.Stem != "Paranoid Android" || p.Dir != "1997 - OK Computer" {
		t.Errorf("unexpected parse: %+v", p)
	}
	if p := ParsePath(`Music/Jay-Z/99 Problems.mp3`); p.RawStem != "99 Problems" {
		t.Errorf("raw stem lost: %+v", p)
	}
	if p := ParsePath(`x\1-03 - Song.mp3`); p.Stem != "Song" {
		t.Errorf("disc-track prefix not stripped: %+v", p)
	}
}

func TestRate(t *testing.T) {
	want := Want{Artist: "Radiohead", Title: "Paranoid Android", Album: "OK Computer", Duration: 383}

	cases := []struct {
		name     string
		path     string
		length   int
		min, max float64
	}{
		{"exact album folder", `@@x\Music\Radiohead\1997 - OK Computer\02 - Paranoid Android.flac`, 384, 0.95, 1},
		{"artist in filename", `@@x\Downloads\Radiohead - Paranoid Android.mp3`, 383, 0.95, 1},
		{"compilation", `@@x\Mixes\Best of 90s\07 Radiohead - Paranoid Android.mp3`, 0, 0.85, 1},
		{"no artist anywhere", `@@x\Mixes\Paranoid Android.mp3`, 383, 0.6, 0.85},
		{"live version", `@@x\Radiohead\Live at Glastonbury\Paranoid Android (Live).mp3`, 400, 0, 0.6},
		{"cover", `@@x\Covers\Some Band - Paranoid Android (Radiohead cover).mp3`, 380, 0, 0.75},
		{"different song", `@@x\Radiohead\OK Computer\03 - Subterranean Homesick Alien.flac`, 267, 0, 0.6},
		{"wrong duration", `@@x\Radiohead\OK Computer\02 - Paranoid Android.flac`, 200, 0.55, 0.75},
	}
	for _, c := range cases {
		s := Rate(want, c.path, c.length)
		if s.Total < c.min || s.Total > c.max {
			t.Errorf("%s: total %.3f not in [%.2f, %.2f] (%+v)", c.name, s.Total, c.min, c.max, s)
		}
	}
}

func TestRateShortTitleSubset(t *testing.T) {
	// "Love" must not auto-match "Love Me Do" just because it is a token subset.
	w := Want{Artist: "The Beatles", Title: "Love"}
	s := Rate(w, `@@x\The Beatles\Please Please Me\08 - Love Me Do.flac`, 0)
	if s.Total >= 0.85 {
		t.Errorf("short title subset auto-matched: %+v", s)
	}
}

func TestRateCyrillic(t *testing.T) {
	w := Want{Artist: "Кино", Title: "Группа крови", Duration: 285}
	s := Rate(w, `@@x\Музыка\Кино\1988 - Группа крови\01. Группа крови.mp3`, 284)
	if s.Total < 0.95 {
		t.Errorf("cyrillic exact match scored low: %+v", s)
	}
}
