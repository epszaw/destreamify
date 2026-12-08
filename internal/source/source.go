// Package source defines download strategies: the places tracks are searched
// for and downloaded from (Soulseek through slskd, and later others), and a
// Chain that tries them in order.
package source

import (
	"context"
	"errors"
	"time"

	"destreamify/internal/results"
	"destreamify/internal/tracks"
)

// Soulseek is the name of the Soulseek strategy. Candidates stored before
// strategies existed have no source and come from it.
const Soulseek = "soulseek"

// Strategy searches one source for tracks and downloads them into the library.
type Strategy interface {
	// Name identifies the strategy; candidates carry it in Source.
	Name() string
	// Search looks for the track and returns a result with ranked candidates,
	// each with Source set to Name. Status is Found, Review, Missing or Error.
	Search(ctx context.Context, t tracks.Track) results.Result
	// Download tries the candidates in order until one succeeds and returns
	// the library path and the candidates with failure reasons filled in.
	// report (may be nil) receives progress updates. When ctx is cancelled
	// with ErrPaused as the cause, the transfer is abandoned at the source too.
	Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(Progress)) (string, []results.Candidate, error)
}

// Skipper is a strategy whose downloads can wait in a queue at the source,
// and be told to give up on it and try the next candidate.
type Skipper interface {
	// SkipQueued skips every queued download, or only those of the given
	// tracks (tracks.Track.Key), and returns how many were skipped.
	SkipQueued(keys ...string) int
}

// AlbumSearcher is a strategy that can find and download a whole album
// folder at once (--album-threshold).
type AlbumSearcher interface {
	// SearchAlbum looks for one folder that holds at least min of the tracks,
	// which are from one album.
	SearchAlbum(ctx context.Context, ts []tracks.Track, min int) AlbumResult
	// QueueAlbum starts downloading every file of the folder. Its wanted
	// tracks are then downloaded with Download (from their AlbumFile
	// candidates), the rest with FetchAlbumRest.
	QueueAlbum(ctx context.Context, a *Album) error
	// FetchAlbumRest moves the folder's other files (tracks not asked for,
	// cover, logs) into dir as they finish, and returns how many it moved.
	FetchAlbumRest(ctx context.Context, a *Album, dir string) (int, error)
}

// AlbumResult is the outcome of SearchAlbum.
type AlbumResult struct {
	Queries []string
	// Album is the best folder, or nil when no folder holds enough tracks.
	Album *Album
	// Tracks has one result per wanted track, in order: Found with the
	// folder's file as the first candidate (AlbumFile set), or Pending when the
	// folder does not hold the track and it needs a search of its own.
	Tracks []results.Result
	Err    error // the last search error, when no folder was found
}

// Album is a folder found by SearchAlbum.
type Album struct {
	Where   string // human-readable location, e.g. `Music\GZA\Liquid Swords from peer`
	Matched int    // wanted tracks the folder holds
	Files   int    // files to download, wanted tracks included
	Rest    int    // files that are not wanted tracks
	Data    any    // strategy-specific details
}

// ErrPaused is the cause to cancel a Download's context with when the user
// pauses it: the transfer is then cancelled at the source too, so it stops
// using the source's queue slot and bandwidth. Plain cancellation (the run
// stops) leaves the transfer running, and the next run picks it up.
var ErrPaused = errors.New("paused")

// Stage is the step a track download is at.
type Stage int

const (
	StageWaitPeer     Stage = iota // every usable peer is busy with another track
	StageConnecting                // download requested from a peer
	StageQueued                    // waiting in the peer's upload queue
	StageTransferring              // bytes are flowing
	StageImporting                 // finished, moving into the library
)

// Progress describes the attempt in flight for one track.
type Progress struct {
	Stage       Stage
	Peer        string
	Attempt     int // 1-based number of the candidate being tried
	Candidates  int
	QueuePlace  int       // place in the peer's queue when known
	GiveUpAt    time.Time // StageQueued: when --queue-timeout moves on to the next candidate
	Transferred int64
	Size        int64
}

// Of returns the name of the strategy a candidate came from.
func Of(c results.Candidate) string {
	if c.Source == "" {
		return Soulseek
	}
	return c.Source
}
