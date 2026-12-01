package tracks

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadCSV(t *testing.T) {
	dir := t.TempDir()

	plain := filepath.Join(dir, "Running.csv")
	_ = os.WriteFile(plain, []byte("\uFEFFartist,title,album,duration\n"+
		"Radiohead,Paranoid Android,OK Computer,6:23\n"+
		",no artist,,\n"+
		"Кино,Группа крови,,285\n"), 0o644)
	ts, err := ReadCSV(plain)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 {
		t.Fatalf("want 2 tracks, got %+v", ts)
	}
	if ts[0].Duration != 383 || ts[0].Playlist != "Running" || ts[1].Duration != 285 {
		t.Errorf("unexpected tracks: %+v", ts)
	}

	exportify := filepath.Join(dir, "liked.csv")
	_ = os.WriteFile(exportify, []byte(`"Track URI","Track Name","Artist Name(s)","Album Name","Duration (ms)"`+"\n"+
		`"spotify:track:1","Get Lucky","Daft Punk;Pharrell Williams","Random Access Memories","369626"`+"\n"), 0o644)
	ts, err = ReadCSV(exportify)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || ts[0].Title != "Get Lucky" || ts[0].Duration != 370 || ts[0].Album != "Random Access Memories" {
		t.Errorf("exportify parse: %+v", ts)
	}
	if ts[0].Key() != "daft punk|get lucky" {
		t.Errorf("key = %q", ts[0].Key())
	}
}

func TestExampleSample(t *testing.T) {
	ts, err := ReadCSV("../../examples/sample.csv")
	if err != nil || len(ts) != 8 {
		t.Fatalf("got %d tracks, %v", len(ts), err)
	}
	if ts[2].Artist != "Nine Inch Nails" || ts[2].Album != "The Slip" || ts[2].Playlist != "sample" {
		t.Errorf("unexpected %+v", ts[2])
	}
}
