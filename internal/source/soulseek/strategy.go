package soulseek

import (
	"context"
	"fmt"

	"destreamify/internal/results"
	"destreamify/internal/source"
	"destreamify/internal/tracks"
)

// Strategy is the Soulseek source.Strategy: it searches peers through slskd
// and downloads from them, one track or a whole album folder at a time.
type Strategy struct {
	Searcher   *Searcher
	Downloader *Downloader
}

var (
	_ source.Strategy      = (*Strategy)(nil)
	_ source.Skipper       = (*Strategy)(nil)
	_ source.AlbumSearcher = (*Strategy)(nil)
)

func (s *Strategy) Name() string { return source.Soulseek }

func (s *Strategy) Search(ctx context.Context, t tracks.Track) results.Result {
	return s.Searcher.SearchTrack(ctx, t)
}

func (s *Strategy) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(source.Progress)) (string, []results.Candidate, error) {
	return s.Downloader.Download(ctx, t, cands, report)
}

func (s *Strategy) SkipQueued(keys ...string) int { return s.Downloader.SkipQueued(keys...) }

func (s *Strategy) SearchAlbum(ctx context.Context, ts []tracks.Track, min int) source.AlbumResult {
	return s.Searcher.SearchAlbum(ctx, ts, min)
}

func (s *Strategy) QueueAlbum(ctx context.Context, a *source.Album) error {
	f, err := folder(a)
	if err != nil {
		return err
	}
	return s.Downloader.EnqueueAlbum(ctx, f)
}

func (s *Strategy) FetchAlbumRest(ctx context.Context, a *source.Album, dir string) (int, error) {
	f, err := folder(a)
	if err != nil {
		return 0, err
	}
	return s.Downloader.FetchFiles(ctx, f.Username, f.Extras, dir)
}

func folder(a *source.Album) (*Folder, error) {
	f, ok := a.Data.(*Folder)
	if !ok {
		return nil, fmt.Errorf("album %s was not found on soulseek", a.Where)
	}
	return f, nil
}
