package source

import (
	"context"
	"errors"
	"slices"
	"testing"

	"destreamify/internal/results"
	"destreamify/internal/tracks"
)

// fake is a strategy with a canned search result that downloads only the
// candidates named in ok.
type fake struct {
	name  string
	res   results.Result
	ok    map[string]bool // Username of candidates that download
	calls [][]string      // Usernames passed to each Download
	skips int
}

func (f *fake) Name() string { return f.name }

func (f *fake) Search(ctx context.Context, t tracks.Track) results.Result { return f.res }

func (f *fake) Download(ctx context.Context, t tracks.Track, cands []results.Candidate, report func(Progress)) (string, []results.Candidate, error) {
	cands = slices.Clone(cands)
	var names []string
	for _, c := range cands {
		names = append(names, c.Username)
	}
	f.calls = append(f.calls, names)
	for i := range cands {
		if cands[i].Failed != "" {
			continue
		}
		if f.ok[cands[i].Username] {
			return f.name + "/" + cands[i].Username, cands, nil
		}
		cands[i].Failed = "nope"
	}
	return "", cands, errors.New(f.name + ": all candidates failed")
}

func (f *fake) SkipQueued(keys ...string) int { return f.skips }

func cand(src, user string, score float64) results.Candidate {
	return results.Candidate{Source: src, Username: user, Score: score}
}

func users(cs []results.Candidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Username)
	}
	return out
}

func TestChainSearch(t *testing.T) {
	ctx := context.Background()
	tr := tracks.Track{Artist: "A", Title: "T"}
	review := &fake{name: "a", res: results.Result{Status: results.Review, Queries: []string{"qa"}, Candidates: []results.Candidate{cand("a", "a1", 0.7)}}}
	found := &fake{name: "b", res: results.Result{Status: results.Found, Queries: []string{"qb"}, Candidates: []results.Candidate{cand("b", "b1", 0.9)}}}
	missing := &fake{name: "c", res: results.Result{Status: results.Missing, Queries: []string{"qc"}}}
	failing := &fake{name: "d", res: results.Result{Status: results.Error, Error: "down"}}

	res := Chain{review, found, missing}.Search(ctx, tr)
	if res.Status != results.Found || !slices.Equal(users(res.Candidates), []string{"b1", "a1"}) || !slices.Equal(res.Queries, []string{"qa", "qb"}) {
		t.Errorf("found: %+v", res)
	}
	res = Chain{missing, review}.Search(ctx, tr)
	if res.Status != results.Review || !slices.Equal(users(res.Candidates), []string{"a1"}) || res.Track != tr {
		t.Errorf("review: %+v", res)
	}
	if res = (Chain{failing, missing}).Search(ctx, tr); res.Status != results.Missing || res.Error != "" {
		t.Errorf("missing: %+v", res)
	}
	if res = (Chain{failing}).Search(ctx, tr); res.Status != results.Error || res.Error != "down" {
		t.Errorf("error: %+v", res)
	}
}

func TestChainDownload(t *testing.T) {
	ctx := context.Background()
	a := &fake{name: "a"}
	b := &fake{name: "b", ok: map[string]bool{"b1": true}}
	cands := []results.Candidate{cand("a", "a1", 1), cand("b", "b1", 1), cand("a", "a2", 1), cand("off", "x", 1)}
	dest, got, err := Chain{a, b}.Download(ctx, tracks.Track{}, cands, nil)
	if err != nil || dest != "b/b1" {
		t.Fatalf("dest %q, err %v", dest, err)
	}
	if !slices.Equal(a.calls[0], []string{"a1", "a2"}) || !slices.Equal(b.calls[0], []string{"b1"}) {
		t.Errorf("calls: a %v, b %v", a.calls, b.calls)
	}
	if got[0].Failed == "" || got[2].Failed == "" || got[1].Failed != "" || got[3].Failed != "" || cands[0].Failed != "" {
		t.Errorf("failures not mapped back (or input changed): %+v", got)
	}

	// Again with what is left: a has nothing usable and is not asked.
	a.calls = nil
	b.ok = nil
	_, _, err = Chain{a, b}.Download(ctx, tracks.Track{}, got, nil)
	if err == nil || err.Error() != "b: all candidates failed" || a.calls != nil {
		t.Errorf("err %v, a calls %v", err, a.calls)
	}
}

// Candidates stored before strategies existed have no Source: they are Soulseek's.
func TestChainLegacySource(t *testing.T) {
	s := &fake{name: Soulseek, ok: map[string]bool{"peer": true}}
	dest, _, err := Chain{s}.Download(context.Background(), tracks.Track{}, []results.Candidate{{Username: "peer"}}, nil)
	if err != nil || dest != "soulseek/peer" {
		t.Errorf("dest %q, err %v", dest, err)
	}
}

func TestChainSkipAndAlbums(t *testing.T) {
	c := Chain{&fake{name: "a", skips: 2}, &fake{name: "b", skips: 1}}
	if n := c.SkipQueued(); n != 3 {
		t.Errorf("skipped %d", n)
	}
	if c.Albums() != nil || c.Get("b") != c[1] || c.Get("z") != nil {
		t.Error("lookup")
	}
}
