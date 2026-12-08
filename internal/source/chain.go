package source

import (
	"context"
	"errors"
	"slices"

	"destreamify/internal/results"
	"destreamify/internal/tracks"
)

// Chain is the enabled strategies, most preferred first.
type Chain []Strategy

// Get returns the strategy with the given name, or nil when it is not enabled.
func (c Chain) Get(name string) Strategy {
	for _, s := range c {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

// Search asks the strategies in order until one finds the track confidently.
// Its candidates come first, then the uncertain ones of the strategies asked
// before it. When none finds it, the result is Review with every uncertain
// candidate, Error when every strategy failed, or Missing.
func (c Chain) Search(ctx context.Context, t tracks.Track) results.Result {
	out := results.Result{Track: t, Status: results.Missing}
	var review []results.Candidate
	errored := 0
	for _, s := range c {
		if ctx.Err() != nil {
			break
		}
		res := s.Search(ctx, t)
		out.Queries = append(out.Queries, res.Queries...)
		out.SearchedAt = res.SearchedAt
		if res.Status == results.Found {
			res.Queries = out.Queries
			res.Candidates = append(res.Candidates, review...)
			return res
		}
		review = append(review, res.Candidates...)
		if res.Status == results.Error {
			errored++
			out.Error = res.Error
		}
	}
	switch {
	case len(review) > 0:
		out.Status, out.Candidates, out.Error = results.Review, review, ""
	case errored > 0 && errored == len(c):
		out.Status = results.Error
	case ctx.Err() != nil:
		out.Status, out.Error = results.Error, ctx.Err().Error()
	default:
		out.Error = ""
	}
	return out
}

// Download hands the candidates to their strategies, in the order the
// strategies first appear among them, until one downloads the track.
// Candidates of strategies that are not enabled are left alone.
func (c Chain) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(Progress)) (string, []results.Candidate, error) {
	cands = slices.Clone(cands)
	var order []string
	for _, x := range cands {
		if n := Of(x); !slices.Contains(order, n) {
			order = append(order, n)
		}
	}
	err := errors.New("all candidates failed")
	for _, name := range order {
		s := c.Get(name)
		if s == nil {
			continue
		}
		var idx []int
		var sub []results.Candidate
		usable := false
		for i, x := range cands {
			if Of(x) == name {
				idx, sub = append(idx, i), append(sub, x)
				usable = usable || x.Failed == ""
			}
		}
		if !usable {
			continue
		}
		dest, tried, e := s.Download(ctx, t, sub, report)
		for k, i := range idx {
			if k < len(tried) {
				cands[i] = tried[k]
			}
		}
		if e == nil {
			return dest, cands, nil
		}
		err = e
		if ctx.Err() != nil {
			return "", cands, e
		}
	}
	return "", cands, err
}

// SkipQueued skips queued downloads in every strategy that has a queue.
func (c Chain) SkipQueued(keys ...string) int {
	n := 0
	for _, s := range c {
		if sk, ok := s.(Skipper); ok {
			n += sk.SkipQueued(keys...)
		}
	}
	return n
}

// Albums returns the first strategy that can download whole albums, or nil.
func (c Chain) Albums() AlbumSearcher {
	for _, s := range c {
		if a, ok := s.(AlbumSearcher); ok {
			return a
		}
	}
	return nil
}
