// Package soulseek is the Soulseek download strategy: it searches and downloads through slskd.
package soulseek

import (
	"context"
	"path"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/source"
	"destreamify/internal/tracks"
)

// SearchConfig tunes the search phase.
type SearchConfig struct {
	Formats         source.Formats // allowed formats, best first
	MinBitrate      int            // kbps; lossy files below are dropped (0 = keep all)
	AutoThreshold   float64        // >= : found
	ReviewThreshold float64        // >= : review; below: ignored
	MaxCandidates   int            // candidates kept per track
	Search          slskd.SearchOptions
}

// Searcher finds candidates for tracks.
type Searcher struct {
	Client  *slskd.Client
	Limiter *rate.Limiter // shared across workers: the Soulseek server bans search floods
	Config  SearchConfig
}

// SearchTrack runs the query chain for one track and returns a ranked result.
func (s *Searcher) SearchTrack(ctx context.Context, t tracks.Track) results.Result {
	now := time.Now()
	res := results.Result{Track: t, SearchedAt: &now}
	want := t.Want()
	byKey := map[string]results.Candidate{}

	var lastErr error
	for _, q := range match.Queries(want) {
		if err := s.Limiter.Wait(ctx); err != nil {
			res.Status, res.Error = results.Error, err.Error()
			return res
		}
		res.Queries = append(res.Queries, q)
		responses, err := s.Client.Search(ctx, q, s.Config.Search)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		best := 0.0
		for _, r := range responses {
			for _, f := range r.Files {
				c, ok := s.candidate(want, r, f)
				if !ok {
					continue
				}
				key := r.Username + "\x00" + f.Filename
				if old, seen := byKey[key]; !seen || c.Score > old.Score {
					byKey[key] = c
				}
				best = max(best, c.Score)
			}
		}
		if best >= s.Config.AutoThreshold {
			break
		}
	}

	cands := make([]results.Candidate, 0, len(byKey))
	for _, c := range byKey {
		cands = append(cands, c)
	}
	source.Rank(cands, s.Config.Formats, s.Config.AutoThreshold)
	if n := s.Config.MaxCandidates; n > 0 && len(cands) > n {
		cands = cands[:n]
	}
	res.Candidates = cands

	switch {
	case len(cands) > 0 && cands[0].Score >= s.Config.AutoThreshold:
		res.Status = results.Found
	case len(cands) > 0:
		res.Status = results.Review
	case lastErr != nil && len(res.Queries) > 0 && ctx.Err() == nil:
		res.Status, res.Error = results.Error, lastErr.Error()
	case ctx.Err() != nil:
		res.Status, res.Error = results.Error, ctx.Err().Error()
	default:
		res.Status = results.Missing
	}
	return res
}

func (s *Searcher) candidate(want match.Want, r slskd.SearchResponse, f slskd.File) (results.Candidate, bool) {
	ext := strings.ToLower(strings.TrimPrefix(f.Extension, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(path.Ext(strings.ReplaceAll(f.Filename, `\`, "/")), "."))
	}
	if !source.IsAudio(ext) || !s.Config.Formats.Allows(ext) {
		return results.Candidate{}, false
	}
	if s.Config.MinBitrate > 0 && !results.IsLossless(ext) && f.BitRate > 0 && f.BitRate < s.Config.MinBitrate {
		return results.Candidate{}, false
	}
	score := match.Rate(want, f.Filename, f.Length).Total
	if score < s.Config.ReviewThreshold {
		return results.Candidate{}, false
	}
	return results.Candidate{
		Source:      source.Soulseek,
		Username:    r.Username,
		Filename:    f.Filename,
		Size:        f.Size,
		Ext:         ext,
		BitRate:     f.BitRate,
		BitDepth:    f.BitDepth,
		SampleRate:  f.SampleRate,
		Length:      f.Length,
		FreeSlot:    r.HasFreeUploadSlot,
		QueueLength: r.QueueLength,
		UploadSpeed: r.UploadSpeed,
		Score:       score,
	}, true
}
