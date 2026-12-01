package tracks

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LikedPlaylist is the playlist name given to Liked Songs from YourLibrary.json.
const LikedPlaylist = "Liked Songs"

// spotifyExport covers the two files of a Spotify account data export
// (Privacy settings → Download your data → Account data) that list tracks:
// YourLibrary.json ("tracks": liked songs) and Playlist1.json, Playlist2.json…
// ("playlists": playlists the user created or collaborates on).
type spotifyExport struct {
	Tracks *[]struct {
		Artist string `json:"artist"`
		Album  string `json:"album"`
		Track  string `json:"track"`
	} `json:"tracks"`
	Playlists *[]struct {
		Name  string `json:"name"`
		Items []struct {
			Track *struct {
				TrackName  string `json:"trackName"`
				ArtistName string `json:"artistName"`
				AlbumName  string `json:"albumName"`
			} `json:"track"`
			LocalTrack *struct {
				URI string `json:"uri"`
			} `json:"localTrack"`
		} `json:"items"`
	} `json:"playlists"`
}

// ReadSpotify reads tracks from a Spotify account data export. path is either
// YourLibrary.json, a Playlist*.json file, or the unpacked export folder, in
// which case all of those files inside it are read.
func ReadSpotify(path string) ([]Track, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return readSpotifyFile(path)
	}
	files, err := spotifyFiles(path)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: no YourLibrary.json or Playlist*.json inside", path)
	}
	var out []Track
	for _, f := range files {
		ts, err := readSpotifyFile(f)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	return out, nil
}

// spotifyFiles finds the track-listing files of an unpacked export folder;
// the archive usually holds them in a "Spotify Account Data" subfolder.
func spotifyFiles(dir string) ([]string, error) {
	var out []string
	for _, d := range []string{dir, filepath.Join(dir, "Spotify Account Data")} {
		for _, pattern := range []string{"YourLibrary.json", "Playlist*.json"} {
			m, err := filepath.Glob(filepath.Join(d, pattern))
			if err != nil {
				return nil, err
			}
			out = append(out, m...)
		}
		if len(out) > 0 {
			break
		}
	}
	return out, nil
}

func readSpotifyFile(path string) ([]Track, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ex spotifyExport
	if err := json.Unmarshal(data, &ex); err != nil {
		return nil, fmt.Errorf("%s: not a Spotify export file: %w", path, err)
	}
	if ex.Tracks == nil && ex.Playlists == nil {
		return nil, fmt.Errorf(`%s: not a Spotify export file (expected "tracks" as in YourLibrary.json or "playlists" as in Playlist1.json)`, path)
	}

	var out []Track
	add := func(t Track) {
		t.Artist, t.Title, t.Album = strings.TrimSpace(t.Artist), strings.TrimSpace(t.Title), strings.TrimSpace(t.Album)
		if t.Artist != "" && t.Title != "" {
			out = append(out, t)
		}
	}
	if ex.Tracks != nil {
		for _, t := range *ex.Tracks {
			add(Track{Artist: t.Artist, Title: t.Track, Album: t.Album, Playlist: LikedPlaylist})
		}
	}
	if ex.Playlists != nil {
		for _, p := range *ex.Playlists {
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = "Untitled playlist"
			}
			for _, it := range p.Items {
				switch {
				case it.Track != nil:
					add(Track{Artist: it.Track.ArtistName, Title: it.Track.TrackName, Album: it.Track.AlbumName, Playlist: name})
				case it.LocalTrack != nil:
					if t, ok := parseLocalURI(it.LocalTrack.URI); ok {
						t.Playlist = name
						add(t)
					}
				}
				// episodes and audiobooks are not music tracks: skipped
			}
		}
	}
	return out, nil
}

// parseLocalURI decodes "spotify:local:Artist:Album:Title:245" (a local file
// added to a playlist). Parts are URL-encoded with '+' for spaces.
func parseLocalURI(uri string) (Track, bool) {
	rest, ok := strings.CutPrefix(uri, "spotify:local:")
	if !ok {
		return Track{}, false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 4 {
		return Track{}, false
	}
	for i, p := range parts {
		v, err := url.QueryUnescape(p)
		if err != nil {
			return Track{}, false
		}
		parts[i] = v
	}
	dur, _ := strconv.Atoi(parts[3])
	return Track{Artist: parts[0], Album: parts[1], Title: parts[2], Duration: dur}, true
}
