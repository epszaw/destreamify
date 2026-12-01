package tracks

import (
	"os"
	"path/filepath"
	"testing"
)

const yourLibrary = `{
  "tracks": [
    {"artist": "Kevin MacLeod", "album": "", "track": "Monkeys Spinning Monkeys", "uri": "spotify:track:1"},
    {"artist": "", "album": "", "track": "no artist", "uri": "spotify:track:2"}
  ],
  "albums": [{"artist": "Nine Inch Nails", "album": "The Slip", "uri": "spotify:album:1"}],
  "shows": [], "episodes": [], "bannedTracks": [], "artists": [], "bannedArtists": [], "other": []
}`

const playlist1 = `{
  "playlists": [
    {
      "name": "Coding",
      "lastModifiedDate": "2026-01-01",
      "items": [
        {"track": {"trackName": "Code Monkey", "artistName": "Jonathan Coulton", "albumName": "Thing a Week III", "trackUri": "spotify:track:3"},
         "episode": null, "localTrack": null, "audiobook": null, "addedDate": "2026-01-01"},
        {"track": null, "episode": {"episodeName": "Some podcast", "showName": "Show", "episodeUri": "spotify:episode:1"},
         "localTrack": null, "audiobook": null, "addedDate": "2026-01-01"},
        {"track": null, "episode": null, "localTrack": {"uri": "spotify:local:Brad+Sucks:Out+of+It:Making+Me+Nervous:181"},
         "audiobook": null, "addedDate": "2026-01-01"}
      ],
      "description": null,
      "numberOfFollowers": 0
    }
  ]
}`

func TestReadSpotify(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my_spotify_data", "Spotify Account Data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "YourLibrary.json")
	pl := filepath.Join(dir, "Playlist1.json")
	_ = os.WriteFile(lib, []byte(yourLibrary), 0o644)
	_ = os.WriteFile(pl, []byte(playlist1), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Userdata.json"), []byte(`{"username": "x"}`), 0o644)

	ts, err := ReadSpotify(lib)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || ts[0] != (Track{Artist: "Kevin MacLeod", Title: "Monkeys Spinning Monkeys", Playlist: LikedPlaylist}) {
		t.Errorf("liked: %+v", ts)
	}

	ts, err = ReadSpotify(pl)
	if err != nil {
		t.Fatal(err)
	}
	want := []Track{
		{Artist: "Jonathan Coulton", Title: "Code Monkey", Album: "Thing a Week III", Playlist: "Coding"},
		{Artist: "Brad Sucks", Title: "Making Me Nervous", Album: "Out of It", Duration: 181, Playlist: "Coding"},
	}
	if len(ts) != len(want) || ts[0] != want[0] || ts[1] != want[1] {
		t.Errorf("playlist: %+v", ts)
	}

	// the unpacked archive folder: both files are read, Userdata.json is not
	ts, err = ReadSpotify(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 3 || ts[0].Playlist != LikedPlaylist || ts[2].Title != "Making Me Nervous" {
		t.Errorf("folder: %+v", ts)
	}

	if _, err := ReadSpotify(filepath.Join(dir, "Userdata.json")); err == nil {
		t.Error("Userdata.json should be rejected")
	}
	if _, err := ReadSpotify(t.TempDir()); err == nil {
		t.Error("empty folder should be rejected")
	}
}

func TestExampleSpotify(t *testing.T) {
	ts, err := ReadSpotify("../../examples/sample.spotify.json")
	if err != nil || len(ts) != 8 {
		t.Fatalf("got %d tracks, %v", len(ts), err)
	}
	last := Track{Artist: "Brad Sucks", Title: "Making Me Nervous", Album: "I Don't Know What I'm Doing", Playlist: "CC Rock"}
	if ts[0].Playlist != "CC Focus" || ts[7] != last {
		t.Errorf("unexpected %+v / %+v", ts[0], ts[7])
	}
}
