package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"
	"golang.org/x/time/rate"

	"destreamify/internal/pipeline"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/tracks"
	"destreamify/internal/tui"
)

type runOptions struct {
	csvs            []string
	logsFile        string
	slskdDownloads  string
	output          string
	flat            bool
	searchWorkers   int
	downloadWorkers int
	perWindow       int
	window          time.Duration
	searchTimeout   time.Duration
	reviewTh        float64
	maxCands        int
	queueTimeout    time.Duration
	stallTimeout    time.Duration
	perPeer         int
	peerCooldown    time.Duration
	retryMissing    bool
	includeReview   bool
}

type plan int

const (
	planSearch plan = iota
	planDownload
	planSkip
)

type item struct {
	key   string
	track tracks.Track
	plan  plan
	cands []results.Candidate
	init  tui.Update // initial row state
}

type runner struct {
	g        *globalFlags
	o        runOptions
	formats  pipeline.Formats
	store    *results.Store
	searcher *pipeline.Searcher
	dl       *pipeline.Downloader
	log      *log.Logger
	items    []item
	send     func(any)
}

// run searches and downloads every track of the CSVs in one go, showing a live table.
func run(ctx context.Context, g *globalFlags, o runOptions) error {
	formats, err := g.formats()
	if err != nil {
		return err
	}
	var input []tracks.Track
	for _, p := range o.csvs {
		ts, err := tracks.ReadCSV(p)
		if err != nil {
			return err
		}
		input = append(input, ts...)
	}
	if len(input) == 0 {
		return errors.New("no tracks in the CSV files")
	}

	client := g.client()
	stderrf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	if err := ensureSlskd(ctx, client, g.slskdURL, o.slskdDownloads, stderrf); err != nil {
		return err
	}

	lf, err := os.OpenFile(o.logsFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	logger := log.New(lf, "", log.LstdFlags)
	logger.Printf("=== run: %s, formats %s, state %s", strings.Join(o.csvs, ", "), formats, g.state)

	unlock, err := lockState(g.state)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := results.Open(g.state)
	if err != nil {
		return err
	}

	r := &runner{
		g: g, o: o, formats: formats, store: store, log: logger,
		searcher: &pipeline.Searcher{
			Client:  client,
			Limiter: rate.NewLimiter(rate.Every(o.window/time.Duration(o.perWindow)), min(o.perWindow, 5)),
			Config: pipeline.SearchConfig{
				Formats:         formats,
				MinBitrate:      g.minBitrate,
				AutoThreshold:   g.auto,
				ReviewThreshold: o.reviewTh,
				MaxCandidates:   o.maxCands,
				Search:          slskd.SearchOptions{Timeout: o.searchTimeout},
			},
		},
		dl: &pipeline.Downloader{
			Client: client,
			Logf:   logger.Printf,
			Config: pipeline.DownloadConfig{
				DownloadsDir: o.slskdDownloads,
				OutputDir:    o.output,
				Flat:         o.flat,
				QueueTimeout: o.queueTimeout,
				StallTimeout: o.stallTimeout,
				PollInterval: time.Second,
				PerPeer:      o.perPeer,
				PeerCooldown: o.peerCooldown,
			},
		},
	}
	if err := r.prepare(input); err != nil {
		return err
	}
	titles := make([]string, len(r.items))
	for i, it := range r.items {
		titles[i] = strings.ReplaceAll(it.track.Artist, ";", ", ") + " - " + it.track.Title
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	start := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.work(ctx)
			r.send(tui.Finished{Interrupted: ctx.Err() != nil})
		}()
	}

	if term.IsTerminal(int(os.Stdout.Fd())) {
		p := tea.NewProgram(tui.New(titles, cancel, "log: "+o.logsFile).WithOutputDir(o.output), tea.WithAltScreen())
		r.send = func(m any) { p.Send(m) }
		start()
		var final tea.Model
		final, err = p.Run()
		cancel()
		wg.Wait()
		if m, ok := final.(tui.Model); ok {
			m.Report(os.Stdout)
			fmt.Println("log:", o.logsFile)
		}
	} else {
		plain := tui.NewPlain(os.Stdout, titles)
		r.send = plain.Send
		start()
		wg.Wait()
	}
	logger.Printf("=== done")
	return err
}

// prepare merges the CSV rows into the state file and decides per unique track
// whether to skip, download stored candidates or search.
func (r *runner) prepare(input []tracks.Track) error {
	return r.store.Update(func(f *results.File) {
		mergeInput(f, input)
		rep := map[string]*results.Result{}
		for i := range f.Results {
			res := &f.Results[i]
			k := res.Track.Key()
			if old, ok := rep[k]; !ok || (res.Status == results.Downloaded && old.Status != results.Downloaded) {
				rep[k] = res
			}
		}
		seen := map[string]bool{}
		for _, t := range input {
			k := t.Key()
			if seen[k] {
				continue
			}
			seen[k] = true
			res := rep[k]
			it := item{key: k, track: t, plan: planSearch}
			switch res.Status {
			case results.Downloaded:
				if _, err := os.Stat(res.File); err == nil {
					it.plan, it.init = planSkip, tui.Update{Phase: tui.Done, Note: "already downloaded"}
					break
				}
				// File is gone from the library: search again.
				for i := range f.Results {
					if f.Results[i].Track.Key() == k {
						f.Results[i].Status = results.Pending
					}
				}
			case results.Found, results.Review:
				if res.Status == results.Review && !r.o.includeReview {
					if r.o.retryMissing {
						break
					}
					it.plan, it.init = planSkip, tui.Update{Phase: tui.NotFound, Note: uncertain(res)}
					break
				}
				if cands := pipeline.Filter(res.Candidates, r.formats, r.g.minBitrate); len(cands) > 0 {
					pipeline.Rank(cands, r.formats, r.g.auto)
					it.plan, it.cands = planDownload, cands
					it.init = tui.Update{Phase: tui.Found, Note: "found · " + quality(&cands[0])}
				}
			case results.Missing:
				if !r.o.retryMissing {
					it.plan, it.init = planSkip, tui.Update{Phase: tui.NotFound, Note: "not found earlier (--retry-missing)"}
				}
			}
			r.items = append(r.items, it)
		}
	})
}

type dlJob struct {
	row   int
	cands []results.Candidate
}

// work runs searches and downloads concurrently: a track starts downloading as
// soon as its search finds it.
func (r *runner) work(ctx context.Context) {
	searchQ := make(chan int, len(r.items))
	dlQ := make(chan dlJob, len(r.items))
	for i, it := range r.items {
		it.init.Row = i
		r.send(it.init)
		switch it.plan {
		case planSearch:
			searchQ <- i
		case planDownload:
			dlQ <- dlJob{row: i, cands: it.cands}
		}
	}
	close(searchQ)

	var swg, dwg sync.WaitGroup
	for range r.o.searchWorkers {
		swg.Add(1)
		go func() {
			defer swg.Done()
			for i := range searchQ {
				if ctx.Err() != nil {
					return
				}
				if job, ok := r.search(ctx, i); ok {
					dlQ <- job
				}
			}
		}()
	}
	go func() { swg.Wait(); close(dlQ) }()
	for range r.o.downloadWorkers {
		dwg.Add(1)
		go func() {
			defer dwg.Done()
			for j := range dlQ {
				if ctx.Err() == nil {
					r.download(ctx, j)
				}
			}
		}()
	}
	dwg.Wait()
}

func (r *runner) search(ctx context.Context, i int) (dlJob, bool) {
	it := r.items[i]
	r.send(tui.Update{Row: i, Phase: tui.Searching, Note: "searching"})
	res := r.searcher.SearchTrack(ctx, it.track)
	if ctx.Err() != nil {
		r.send(tui.Update{Row: i, Phase: tui.Waiting, Note: "interrupted"})
		return dlJob{}, false // keep the previous status so the track is searched again
	}
	if err := r.store.Update(func(f *results.File) { applySearch(f, it.key, res) }); err != nil {
		r.log.Printf("saving state: %v", err)
	}
	r.log.Printf("search %s  queries=%q", describe(res), res.Queries)

	switch {
	case res.Status == results.Found || (res.Status == results.Review && r.o.includeReview):
		r.send(tui.Update{Row: i, Phase: tui.Found, Note: "found · " + quality(res.Best())})
		return dlJob{row: i, cands: res.Candidates}, true
	case res.Status == results.Review:
		r.send(tui.Update{Row: i, Phase: tui.NotFound, Note: uncertain(&res)})
	case res.Status == results.Error:
		r.send(tui.Update{Row: i, Phase: tui.Failed, Note: "search: " + res.Error})
	default:
		r.send(tui.Update{Row: i, Phase: tui.NotFound, Note: "not found"})
	}
	return dlJob{}, false
}

func (r *runner) download(ctx context.Context, j dlJob) {
	it := r.items[j.row]
	r.send(tui.Update{Row: j.row, Phase: tui.Downloading, Note: "starting"})
	dest, cands, err := r.dl.Download(ctx, it.track, j.cands, func(p pipeline.Progress) {
		r.send(progressUpdate(j.row, p))
	})
	if ctx.Err() != nil {
		r.send(tui.Update{Row: j.row, Phase: tui.Waiting, Note: "interrupted"})
		return // slskd may still finish the transfer; the next run imports it
	}
	if err := r.store.Update(func(f *results.File) { applyDownload(f, it.key, dest, cands, err) }); err != nil {
		r.log.Printf("saving state: %v", err)
	}
	if err != nil {
		r.log.Printf("failed   %s: %v", it.track, err)
		r.send(tui.Update{Row: j.row, Phase: tui.Failed, Note: err.Error()})
		return
	}
	r.log.Printf("ok       %s -> %s", it.track, dest)
	note := ""
	if b := firstUsable(cands); b != nil {
		note = quality(b)
	}
	r.send(tui.Update{Row: j.row, Phase: tui.Done, Note: note})
}

func progressUpdate(row int, p pipeline.Progress) tui.Update {
	u := tui.Update{Row: row, Phase: tui.Downloading, Size: p.Size, Done: p.Transferred}
	peer := p.Peer
	if p.Candidates > 1 {
		peer = fmt.Sprintf("%s (%d/%d)", p.Peer, p.Attempt, p.Candidates)
	}
	switch p.Stage {
	case pipeline.StageWaitPeer:
		u.Note = "waiting for a free peer"
	case pipeline.StageConnecting:
		u.Note = "requesting from " + peer
	case pipeline.StageQueued:
		u.Note = "queued at " + peer
		if p.QueuePlace > 0 {
			u.Note += fmt.Sprintf(", #%d", p.QueuePlace)
		}
	case pipeline.StageTransferring, pipeline.StageImporting:
		u.Bar = true
		if p.Stage == pipeline.StageImporting {
			u.Done = p.Size
		}
	}
	return u
}

func quality(c *results.Candidate) string {
	if c == nil {
		return ""
	}
	if c.BitRate > 0 && !c.Lossless() {
		return fmt.Sprintf("%s %d", c.Ext, c.BitRate)
	}
	return c.Ext
}

func uncertain(r *results.Result) string {
	if b := r.Best(); b != nil {
		return fmt.Sprintf("uncertain match %.2f (--include-review)", b.Score)
	}
	return "uncertain match (--include-review)"
}

// mergeInput adds new CSV rows to the state and refreshes metadata of known ones.
func mergeInput(f *results.File, input []tracks.Track) {
	have := map[string]int{}
	for i, r := range f.Results {
		have[r.Track.Key()+"\x00"+r.Track.Playlist] = i
	}
	for _, t := range input {
		id := t.Key() + "\x00" + t.Playlist
		if i, ok := have[id]; ok {
			f.Results[i].Track = t // album, duration may have been fixed in the CSV
			continue
		}
		have[id] = len(f.Results)
		f.Results = append(f.Results, results.Result{Track: t, Status: results.Pending})
	}
}

func applySearch(f *results.File, key string, res results.Result) {
	for i := range f.Results {
		r := &f.Results[i]
		if r.Track.Key() != key || r.Status == results.Downloaded {
			continue
		}
		r.Status, r.Queries, r.Candidates, r.Error, r.SearchedAt =
			res.Status, res.Queries, res.Candidates, res.Error, res.SearchedAt
	}
}

func describe(r results.Result) string {
	s := fmt.Sprintf("%-8s", r.Status)
	if b := r.Best(); b != nil {
		s += fmt.Sprintf(" %.2f %-8s %s", b.Score, quality(b), b.Username)
	}
	s += "  " + r.Track.String()
	if r.Error != "" {
		s += "  (" + r.Error + ")"
	}
	return s
}

func firstUsable(cs []results.Candidate) *results.Candidate {
	for i := range cs {
		if cs[i].Failed == "" {
			return &cs[i]
		}
	}
	return nil
}

// mergeCandidates puts the candidates tried in this run first (in the order and
// with the failure reasons of this run) and keeps the stored ones that were
// filtered out by --format, so a later run with other formats can still use them.
func mergeCandidates(tried, stored []results.Candidate) []results.Candidate {
	key := func(c results.Candidate) string { return c.Username + "\x00" + c.Filename }
	seen := map[string]bool{}
	out := make([]results.Candidate, 0, len(stored))
	for _, c := range tried {
		seen[key(c)] = true
		out = append(out, c)
	}
	for _, c := range stored {
		if !seen[key(c)] {
			out = append(out, c)
		}
	}
	return out
}

func applyDownload(f *results.File, key, dest string, cands []results.Candidate, err error) {
	for i := range f.Results {
		r := &f.Results[i]
		if r.Track.Key() != key {
			continue
		}
		r.Candidates = mergeCandidates(cands, r.Candidates)
		if err != nil {
			r.Status, r.Error = results.Failed, err.Error()
			continue
		}
		r.Status, r.File, r.Error = results.Downloaded, dest, ""
	}
}
