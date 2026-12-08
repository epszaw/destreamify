package source

import (
	"testing"

	"destreamify/internal/results"
)

func TestParseFormats(t *testing.T) {
	f, err := ParseFormats(" MP3, .flac ,wav,mp3")
	if err != nil || f.String() != "mp3,flac,wav" {
		t.Fatalf("got %v, %v", f, err)
	}
	if _, err := ParseFormats("mp3,mp4"); err == nil {
		t.Error("mp4 should be rejected")
	}
	if _, err := ParseFormats(" , "); err == nil {
		t.Error("empty list should be rejected")
	}
}

func TestFormatsRank(t *testing.T) {
	f, _ := ParseFormats("mp3,flac")
	if f.Rank("mp3") != 0 || f.Rank("flac") != 1 || f.Allows("ogg") {
		t.Errorf("unexpected ranks for %v", f)
	}
	w, _ := ParseFormats("mp3,*,flac")
	if w.Rank("ogg") != 1 || w.Rank("flac") != 2 || w.Allows("jpg") {
		t.Errorf("wildcard ranks wrong for %v", w)
	}
}

func TestRankPrefersMp3Quality(t *testing.T) {
	formats, _ := ParseFormats("mp3,flac")
	cands := []results.Candidate{
		{Username: "flac", Ext: "flac", Score: 0.95, FreeSlot: true},
		{Username: "mp3-128", Ext: "mp3", BitRate: 128, Score: 0.95, FreeSlot: true},
		{Username: "mp3-v0", Ext: "mp3", BitRate: 245, Score: 0.95, FreeSlot: true},
		{Username: "mp3-320-busy", Ext: "mp3", BitRate: 320, Score: 0.95, QueueLength: 40},
		{Username: "mp3-320-review", Ext: "mp3", BitRate: 320, Score: 0.70, FreeSlot: true},
	}
	cands = Filter(cands, formats, 192)
	Rank(cands, formats, 0.85)

	var got []string
	for _, c := range cands {
		got = append(got, c.Username)
	}
	// 320 beats V0 even with a queue; flac only after all confident mp3; uncertain last; 128k filtered.
	want := []string{"mp3-320-busy", "mp3-v0", "flac", "mp3-320-review"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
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
