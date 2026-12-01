package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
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
	spotify         []string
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
	force           bool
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

	// Work queues. Every queued or running job is counted in pending; when it
	// drops to zero the view gets Finished. With keepOpen (the interactive
	// table) the queues stay open for retries until ctx is cancelled.
	searchQ  chan int
	dlQ      chan dlJob
	keepOpen bool
	mu       sync.Mutex
	pending  int
	closed   bool

	// withReview: download uncertain matches too. Starts as --include-review,
	// turned on during the run with the i key.
	withReview atomic.Bool
}

func newRunner(g *globalFlags, o runOptions, formats pipeline.Formats, store *results.Store, logger *log.Logger, client *slskd.Client) *runner {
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
				Overwrite:    o.force,
			},
		},
	}
	r.withReview.Store(o.includeReview)
	return r
}

// readInput reads the wanted tracks from the --csv and --spotify files.
func readInput(o runOptions) ([]tracks.Track, error) {
	var input []tracks.Track
	for _, p := range o.csvs {
		ts, err := tracks.ReadCSV(p)
		if err != nil {
			return nil, err
		}
		input = append(input, ts...)
	}
	for _, p := range o.spotify {
		ts, err := tracks.ReadSpotify(p)
		if err != nil {
			return nil, err
		}
		input = append(input, ts...)
	}
	if len(input) == 0 {
		return nil, errors.New("no tracks in the input files")
	}
	return input, nil
}

// playlists lists the playlists of the input in order of first appearance.
func playlists(input []tracks.Track) []tui.Playlist {
	var out []tui.Playlist
	idx := map[string]int{}
	for _, t := range input {
		i, ok := idx[t.Playlist]
		if !ok {
			i = len(out)
			idx[t.Playlist] = i
			out = append(out, tui.Playlist{Name: t.Playlist})
		}
		out[i].Tracks++
	}
	return out
}

// keepPlaylists returns the tracks of the selected playlists.
func keepPlaylists(input []tracks.Track, pls []tui.Playlist, sel []bool) []tracks.Track {
	keep := map[string]bool{}
	for i, p := range pls {
		keep[p.Name] = sel[i]
	}
	var out []tracks.Track
	for _, t := range input {
		if keep[t.Playlist] {
			out = append(out, t)
		}
	}
	return out
}

// pickPlaylists lets the user choose the playlists to download in a
// full-screen list. With a single playlist there is nothing to choose.
// ok is false when the user quit.
func pickPlaylists(input []tracks.Track) ([]tracks.Track, bool, error) {
	pls := playlists(input)
	if len(pls) < 2 {
		return input, true, nil
	}
	final, err := tea.NewProgram(tui.NewPicker(pls), tea.WithAltScreen()).Run()
	if err != nil {
		return nil, false, err
	}
	sel, ok := final.(tui.Picker).Selected()
	if !ok {
		return nil, false, nil
	}
	return keepPlaylists(input, pls, sel), true, nil
}

// run searches and downloads every input track in one go, showing a live table.
func run(ctx context.Context, g *globalFlags, o runOptions) error {
	formats, err := g.formats()
	if err != nil {
		return err
	}
	input, err := readInput(o)
	if err != nil {
		return err
	}
	if len(o.spotify) > 0 && term.IsTerminal(int(os.Stdout.Fd())) {
		var ok bool
		if input, ok, err = pickPlaylists(input); err != nil {
			return err
		} else if !ok {
			fmt.Println("cancelled, nothing downloaded")
			return nil
		}
	}

	client := g.client()
	stderrf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	if err := ensureSlskd(ctx, client, g.slskdURL, o.slskdDownloads, stderrf); err != nil {
		return err
	}

	if err := ensureParent(o.logsFile); err != nil {
		return err
	}
	if err := ensureParent(g.state); err != nil {
		return err
	}
	lf, err := os.OpenFile(o.logsFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	logger := log.New(lf, "", log.LstdFlags)
	logger.Printf("=== run: %s, formats %s, state %s", strings.Join(append(append([]string{}, o.csvs...), o.spotify...), ", "), formats, g.state)

	unlock, err := lockState(g.state)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := results.Open(g.state)
	if err != nil {
		return err
	}

	r := newRunner(g, o, formats, store, logger, client)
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
		}()
	}

	if term.IsTerminal(int(os.Stdout.Fd())) {
		view := tui.New(titles, cancel).
			WithOutputDir(o.output).
			WithLogFile(o.logsFile, tildePath(o.logsFile)).
			WithRetry(func(rows []int) { r.retry(ctx, rows) }).
			WithIncludeReview(o.includeReview, func(rows []int, all bool) { r.includeReview(ctx, rows, all) }).
			WithSkip(func(rows []int) int {
				keys := make([]string, len(rows))
				for k, i := range rows {
					keys[k] = r.items[i].key
				}
				n := r.dl.SkipQueued(keys...)
				r.log.Printf("skip: %d queued download(s) moved to the next peer", n)
				return n
			})
		p := tea.NewProgram(view, tea.WithAltScreen())
		r.send = func(m any) { p.Send(m) }
		r.keepOpen = true
		start()
		var final tea.Model
		final, err = p.Run()
		cancel()
		wg.Wait()
		if m, ok := final.(tui.Model); ok {
			m.Report(os.Stdout)
			fmt.Println("log:", tildePath(o.logsFile))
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

// prepare merges the input tracks into the state file and decides per unique track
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
				if r.o.force {
					// Download again into --output, from the stored candidates
					// when they still fit, otherwise after a new search.
					cands := pipeline.Filter(res.Candidates, r.formats, r.g.minBitrate)
					status := results.Pending
					if len(cands) > 0 {
						status = results.Found
						pipeline.Rank(cands, r.formats, r.g.auto)
						it.plan, it.cands = planDownload, cands
						it.init = tui.Update{Phase: tui.Found, Note: "found · " + quality(&cands[0])}
					}
					setStatus(f, k, status)
					break
				}
				if _, err := os.Stat(res.File); err == nil {
					it.plan, it.init = planSkip, tui.Update{Phase: tui.Done, Note: "already downloaded"}
					break
				}
				// File is gone from the library: search again.
				setStatus(f, k, results.Pending)
			case results.Found, results.Review:
				if res.Status == results.Review && !r.o.includeReview {
					if r.o.retryMissing {
						break
					}
					it.plan, it.init = planSkip, tui.Update{Phase: tui.Review, Note: uncertain(res)}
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
// soon as its search finds it. It returns when the queues are closed: once all
// work is done (or, with keepOpen, once ctx is cancelled).
func (r *runner) work(ctx context.Context) {
	r.searchQ = make(chan int, len(r.items))
	r.dlQ = make(chan dlJob, len(r.items))
	var initial []func()
	for i, it := range r.items {
		it.init.Row = i
		r.send(it.init)
		switch it.plan {
		case planSearch:
			initial = append(initial, func() { r.searchQ <- i })
		case planDownload:
			initial = append(initial, func() { r.dlQ <- dlJob{row: i, cands: it.cands} })
		}
	}
	r.add(len(initial) + 1) // +1 holds the queues open while they are filled
	for _, enqueue := range initial {
		enqueue()
	}
	go func() {
		<-ctx.Done()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.pending == 0 {
			r.closeQueues()
		}
	}()

	var wg sync.WaitGroup
	for range r.o.searchWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range r.searchQ {
				if ctx.Err() == nil {
					if job, ok := r.search(ctx, i); ok && r.add(1) {
						r.dlQ <- job
					}
				}
				r.done(ctx)
			}
		}()
	}
	for range r.o.downloadWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range r.dlQ {
				if ctx.Err() == nil {
					r.download(ctx, j)
				}
				r.done(ctx)
			}
		}()
	}
	r.done(ctx) // queues filled
	wg.Wait()
}

// retry searches again the given rows (failed or not found ones).
func (r *runner) retry(ctx context.Context, rows []int) {
	if ctx.Err() != nil || !r.add(len(rows)) {
		return
	}
	r.log.Printf("retry %d track(s)", len(rows))
	for _, i := range rows {
		r.send(tui.Update{Row: i, Phase: tui.Waiting, Note: "retry queued"})
		r.searchQ <- i
	}
}

// includeReview downloads the given rows (uncertain matches) from their stored
// candidates. With all, later searches in this run download uncertain matches
// too, as with --include-review; without it only these rows are (the selected
// row in the TUI).
func (r *runner) includeReview(ctx context.Context, rows []int, all bool) {
	if all {
		r.withReview.Store(true)
		r.log.Printf("including uncertain matches (%d now)", len(rows))
	} else {
		r.log.Printf("downloading %d selected uncertain match(es)", len(rows))
	}
	var jobs []dlJob
	r.store.View(func(f *results.File) {
		for _, i := range rows {
			key := r.items[i].key
			var cands []results.Candidate
			for _, res := range f.Results {
				if res.Track.Key() == key && len(res.Candidates) > 0 {
					cands = pipeline.Filter(res.Candidates, r.formats, r.g.minBitrate)
					break
				}
			}
			if len(cands) == 0 {
				r.send(tui.Update{Row: i, Phase: tui.Failed, Note: "no usable candidates"})
				continue
			}
			pipeline.Rank(cands, r.formats, r.g.auto)
			jobs = append(jobs, dlJob{row: i, cands: cands})
		}
	})
	if len(jobs) == 0 || ctx.Err() != nil || !r.add(len(jobs)) {
		return
	}
	for _, j := range jobs {
		r.send(tui.Update{Row: j.row, Phase: tui.Found, Note: "found · " + quality(&j.cands[0])})
		r.dlQ <- j
	}
}

// add counts n new jobs; false when the queues are already closed.
func (r *runner) add(n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.pending += n
	return true
}

// done marks one job finished. When nothing is left the view gets Finished,
// and the queues are closed unless retries are still possible.
func (r *runner) done(ctx context.Context) {
	r.mu.Lock()
	r.pending--
	idle := r.pending == 0
	if idle && (!r.keepOpen || ctx.Err() != nil) {
		r.closeQueues()
	}
	r.mu.Unlock()
	if idle {
		r.send(tui.Finished{Interrupted: ctx.Err() != nil})
	}
}

// closeQueues must be called with r.mu held.
func (r *runner) closeQueues() {
	if !r.closed {
		r.closed = true
		close(r.searchQ)
		close(r.dlQ)
	}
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
	case res.Status == results.Found || (res.Status == results.Review && r.withReview.Load()):
		r.send(tui.Update{Row: i, Phase: tui.Found, Note: "found · " + quality(res.Best())})
		return dlJob{row: i, cands: res.Candidates}, true
	case res.Status == results.Review:
		r.send(tui.Update{Row: i, Phase: tui.Review, Note: uncertain(&res)})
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
	if r := []rune(peer); len(r) > 16 { // keep the countdown visible in the note
		peer = string(r[:15]) + "…"
	}
	if p.Candidates > 1 {
		peer = fmt.Sprintf("%s (%d/%d)", p.Peer, p.Attempt, p.Candidates)
	}
	switch p.Stage {
	case pipeline.StageWaitPeer:
		u.Note = "waiting for a free peer"
	case pipeline.StageConnecting:
		u.Note = "requesting from " + peer
	case pipeline.StageQueued:
		u.Queued = true
		u.Note = "queued at " + peer
		if p.QueuePlace > 0 {
			u.Note += fmt.Sprintf(", #%d", p.QueuePlace)
		}
		if !p.GiveUpAt.IsZero() {
			next := "next peer"
			if p.Attempt >= p.Candidates {
				next = "give up"
			}
			u.Note += fmt.Sprintf(" · %s in %s", next, mmss(time.Until(p.GiveUpAt)))
		}
	case pipeline.StageTransferring, pipeline.StageImporting:
		u.Bar = true
		if p.Stage == pipeline.StageImporting {
			u.Done = p.Size
		}
	}
	return u
}

// mmss formats a countdown as m:ss.
func mmss(d time.Duration) string {
	s := max(0, int(d.Round(time.Second).Seconds()))
	return fmt.Sprintf("%d:%02d", s/60, s%60)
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

// mergeInput adds new input tracks to the state and refreshes metadata of known ones.
func mergeInput(f *results.File, input []tracks.Track) {
	have := map[string]int{}
	for i, r := range f.Results {
		have[r.Track.Key()+"\x00"+r.Track.Playlist] = i
	}
	for _, t := range input {
		id := t.Key() + "\x00" + t.Playlist
		if i, ok := have[id]; ok {
			f.Results[i].Track = t // album, duration may have been fixed in the input
			continue
		}
		have[id] = len(f.Results)
		f.Results = append(f.Results, results.Result{Track: t, Status: results.Pending})
	}
}

// setStatus sets the status of every playlist entry of the track.
func setStatus(f *results.File, key string, s results.Status) {
	for i := range f.Results {
		if f.Results[i].Track.Key() == key {
			f.Results[i].Status = s
		}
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
