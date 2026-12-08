// Package library places downloaded files into the output folder.
package library

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/tracks"
)

// Library is the output folder.
type Library struct {
	Dir       string // --output
	Flat      bool   // every file directly in Dir, no Artist/Album folders
	Overwrite bool   // replace a file already at the destination (otherwise it is kept)
}

// Destination is the path of a track with the given extension:
// <Dir>/<Artist>/<Album>/<Artist> - <Title>.<ext>, or <Dir>/<Artist> - <Title>.<ext> when flat.
func (l *Library) Destination(t tracks.Track, ext string) string {
	artist := sanitize(match.PrimaryArtist(t.Artist))
	name := sanitize(artist+" - "+t.Title) + "." + ext
	if l.Flat {
		return filepath.Join(l.Dir, name)
	}
	parts := []string{l.Dir, artist}
	if t.Album != "" {
		parts = append(parts, sanitize(t.Album))
	}
	return filepath.Join(append(parts, name)...)
}

// AlbumDir is the folder of an album downloaded as a whole:
// <Dir>/<Artist>/<Album>, or <Dir>/<Artist> - <Album> when flat.
func (l *Library) AlbumDir(t tracks.Track) string {
	artist := sanitize(match.PrimaryArtist(t.Artist))
	if l.Flat {
		return filepath.Join(l.Dir, sanitize(artist+" - "+t.Album))
	}
	return filepath.Join(l.Dir, artist, sanitize(t.Album))
}

// Path is where a downloaded candidate of the track goes: Destination, or for
// a file of an album folder its remote name (remote) in AlbumDir.
func (l *Library) Path(t tracks.Track, c *results.Candidate, remote string) string {
	if c.AlbumFile {
		return filepath.Join(l.AlbumDir(t), SanitizeFile(path.Base(remote)))
	}
	return l.Destination(t, c.Ext)
}

// Place moves src to dest, copying across filesystems. A file already at
// dest is kept unless Overwrite is set; src is then left where it is.
func (l *Library) Place(src, dest string) (string, error) {
	if _, err := os.Stat(dest); err == nil && !l.Overwrite {
		return dest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(src, dest); err != nil {
		// Different filesystems: copy, then remove the source.
		if err := copyFile(src, dest); err != nil {
			return "", err
		}
		_ = os.Remove(src)
	}
	return dest, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// SanitizeFile is sanitize for a file name: the extension survives truncation.
func SanitizeFile(name string) string {
	ext := path.Ext(name)
	if len(ext) > 10 || strings.ContainsAny(ext, " ") {
		ext = ""
	}
	if ext == "" {
		return sanitize(name)
	}
	return sanitize(strings.TrimSuffix(name, ext)) + "." + sanitize(ext[1:])
}

func sanitize(s string) string {
	s = strings.ReplaceAll(s, ": ", " - ")
	s = strings.Map(func(r rune) rune {
		switch r {
		case ':':
			return '-'
		case '/', '\\', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, s)
	s = strings.Trim(strings.Join(strings.Fields(s), " "), ". ")
	if r := []rune(s); len(r) > 120 {
		s = strings.TrimSpace(string(r[:120]))
	}
	if s == "" {
		s = "_"
	}
	return s
}
