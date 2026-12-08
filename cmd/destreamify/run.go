package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"
	"golang.org/x/time/rate"

	"destreamify/internal/library"
	"destreamify/internal/match"
	"destreamify/internal/results"
	"destreamify/internal/slskd"
	"destreamify/internal/source"
	"destreamify/internal/source/archive"
	"destreamify/internal/source/soulseek"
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
	albumThreshold  int
	sources         []string // strategy names, most preferred first; empty: soulseek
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
	g       *globalFlags
	o       runOptions
	formats source.Formats
	store   *results.Store
	sources source.Chain     // download strategies, most preferred first
	lib     *library.Library // --output
	log     *log.Logger
	items   []item
	send    func(any)

	// Work queues. Every queued or running job is counted in pending; when it
	// drops to zero the view gets Finished. With keepOpen (the interactive
	// table) the queues stay open for retries until ctx is cancelled.
	searchQ  chan int
	dlQ      chan dlJob
	albumQ   chan []int     // rows of one album, searched as a folder
	bg       sync.WaitGroup // album extras downloads
	keepOpen bool
	mu       sync.Mutex
	pending  int
	closed   bool

	// withReview: download uncertain matches too. Starts as --include-review,
	// set once at the start.
	withReview atomic.Bool

	// Pausing with P and R in the table, guarded by mu. A paused row that is
	// still queued is parked when a worker takes it; a running one has its job
	// context cancelled with source.ErrPaused and is parked when it stops.
	// Parked jobs are not counted in pending.
	live    map[int]bool // queued or running
	paused  map[int]bool
	parked  map[int]dlJob // nil cands: search again
	running map[int]context.CancelCauseFunc
}

func newRunner(g *globalFlags, o runOptions, formats source.Formats, store *results.Store, logger *log.Logger, client *slskd.Client) *runner {
	lib := &library.Library{Dir: o.output, Flat: o.flat, Overwrite: o.force}
	slsk := &soulseek.Strategy{
		Searcher: &soulseek.Searcher{
			Client:  client,
			Limiter: rate.NewLimiter(rate.Every(o.window/time.Duration(o.perWindow)), min(o.perWindow, 5)),
			Config: soulseek.SearchConfig{
				Formats:         formats,
				MinBitrate:      g.minBitrate,
				AutoThreshold:   g.auto,
				ReviewThreshold: o.reviewTh,
				MaxCandidates:   o.maxCands,
				Search:          slskd.SearchOptions{Timeout: o.searchTimeout},
			},
		},
		Downloader: &soulseek.Downloader{
			Client:  client,
			Library: lib,
			Logf:    logger.Printf,
			Config: soulseek.DownloadConfig{
				DownloadsDir: o.slskdDownloads,
				QueueTimeout: o.queueTimeout,
				StallTimeout: o.stallTimeout,
				PollInterval: time.Second,
				PerPeer:      o.perPeer,
				PeerCooldown: o.peerCooldown,
			},
		},
	}
	r := &runner{
		g: g, o: o, formats: formats, store: store, log: logger,
		sources: chain(sourceNames(o.sources), slsk, &archive.Strategy{
			// archive.org asks API clients to go easy on it.
			Limiter: rate.NewLimiter(rate.Every(time.Second), 2),
			Library: lib,
			Logf:    logger.Printf,
			Config: archive.Config{
				BaseURL:         archiveURL,
				Formats:         formats,
				MinBitrate:      g.minBitrate,
				AutoThreshold:   g.auto,
				ReviewThreshold: o.reviewTh,
				MaxCandidates:   o.maxCands,
				StallTimeout:    o.stallTimeout,
			},
		}),
		lib: lib,
	}
	r.withReview.Store(o.includeReview)
	r.live, r.paused, r.parked = map[int]bool{}, map[int]bool{}, map[int]dlJob{}
	r.running = map[int]context.CancelCauseFunc{}
	return r
}

// archiveURL overrides the archive.org address (tests).
var archiveURL string

// knownSources are the strategies --sources accepts.
var knownSources = []string{source.Soulseek, archive.Name}

// sourceNames is --sources, or soulseek when it is empty.
func sourceNames(names []string) []string {
	if len(names) == 0 {
		return []string{source.Soulseek}
	}
	return names
}

// checkSources validates --sources.
func checkSources(names []string) ([]string, error) {
	names = sourceNames(names)
	for i, n := range names {
		if !slices.Contains(knownSources, n) {
			return nil, fmt.Errorf("--sources: unknown source %q (known: %s)", n, strings.Join(knownSources, ", "))
		}
		if slices.Contains(names[:i], n) {
			return nil, fmt.Errorf("--sources: %s is listed twice", n)
		}
	}
	return names, nil
}

// chain picks the named strategies, in the given order.
func chain(names []string, all ...source.Strategy) source.Chain {
	var c source.Chain
	for _, n := range names {
		for _, s := range all {
			if s.Name() == n {
				c = append(c, s)
			}
		}
	}
	return c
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

	names, err := checkSources(o.sources)
	if err != nil {
		return err
	}
	client := g.client()
	if slices.Contains(names, source.Soulseek) {
		stderrf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
		if err := ensureSlskd(ctx, client, g.slskdURL, o.slskdDownloads, stderrf); err != nil {
			return err
		}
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
			WithIncludeReview(func(rows []int) { r.includeReview(ctx, rows) }).
			WithPause(r.pause, r.resume).
			WithSkip(func(rows []int) int {
				keys := make([]string, len(rows))
				for k, i := range rows {
					keys[k] = r.items[i].key
				}
				n := r.sources.SkipQueued(keys...)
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
					cands := source.Filter(res.Candidates, r.formats, r.g.minBitrate)
					status := results.Pending
					if len(cands) > 0 {
						status = results.Found
						source.Rank(cands, r.formats, r.g.auto)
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
				if cands := source.Filter(res.Candidates, r.formats, r.g.minBitrate); len(cands) > 0 {
					source.Rank(cands, r.formats, r.g.auto)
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
	var groups [][]int
	if r.sources.Albums() != nil {
		groups = albumGroups(r.items, r.o.albumThreshold)
	}
	inAlbum := map[int]bool{}
	for _, g := range groups {
		for _, i := range g {
			inAlbum[i] = true
		}
	}
	r.searchQ = make(chan int, len(r.items))
	r.dlQ = make(chan dlJob, len(r.items))
	r.albumQ = make(chan []int, len(groups))
	var initial []func()
	for _, g := range groups {
		initial = append(initial, func() { r.queueAlbum(g) })
	}
	for i, it := range r.items {
		it.init.Row = i
		r.send(it.init)
		switch it.plan {
		case planSearch:
			if !inAlbum[i] {
				initial = append(initial, func() { r.queueSearch(i) })
			}
		case planDownload:
			initial = append(initial, func() { r.queueDownload(dlJob{row: i, cands: it.cands}) })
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
			sq, aq := r.searchQ, r.albumQ
			for sq != nil || aq != nil {
				select {
				case i, ok := <-sq:
					if !ok {
						sq = nil
						continue
					}
					if ctx.Err() == nil {
						if jctx, ok := r.begin(ctx, dlJob{row: i}); ok {
							job, found := r.search(jctx, i)
							if !r.finish(ctx, jctx, dlJob{row: i}, found) && found && r.add(1) {
								r.dlQ <- job // still live: finish kept it
							}
						}
					}
					r.done(ctx)
				case g, ok := <-aq:
					if !ok {
						aq = nil
						continue
					}
					if ctx.Err() == nil {
						r.album(ctx, g)
					}
					r.done(ctx)
				}
			}
		}()
	}
	for range r.o.downloadWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range r.dlQ {
				if ctx.Err() == nil {
					if jctx, ok := r.begin(ctx, j); ok {
						cands := r.download(jctx, j)
						r.finish(ctx, jctx, dlJob{row: j.row, cands: cands}, false)
					}
				}
				r.done(ctx)
			}
		}()
	}
	r.done(ctx) // queues filled
	wg.Wait()
	r.bg.Wait()
}

// retry searches again the given rows (failed or not found ones).
func (r *runner) retry(ctx context.Context, rows []int) {
	if ctx.Err() != nil || !r.add(len(rows)) {
		return
	}
	r.log.Printf("retry %d track(s)", len(rows))
	for _, i := range rows {
		r.send(tui.Update{Row: i, Phase: tui.Waiting, Note: "retry queued"})
		r.queueSearch(i)
	}
}

// includeReview downloads the given rows (uncertain matches) from their stored
// candidates (enter in the table).
func (r *runner) includeReview(ctx context.Context, rows []int) {
	r.log.Printf("downloading %d uncertain match(es)", len(rows))
	var jobs []dlJob
	r.store.View(func(f *results.File) {
		for _, i := range rows {
			key := r.items[i].key
			var cands []results.Candidate
			for _, res := range f.Results {
				if res.Track.Key() == key && len(res.Candidates) > 0 {
					cands = source.Filter(res.Candidates, r.formats, r.g.minBitrate)
					break
				}
			}
			if len(cands) == 0 {
				r.send(tui.Update{Row: i, Phase: tui.Failed, Note: "no usable candidates"})
				continue
			}
			source.Rank(cands, r.formats, r.g.auto)
			jobs = append(jobs, dlJob{row: i, cands: cands})
		}
	})
	if len(jobs) == 0 || ctx.Err() != nil || !r.add(len(jobs)) {
		return
	}
	for _, j := range jobs {
		r.send(tui.Update{Row: j.row, Phase: tui.Found, Note: "found · " + quality(&j.cands[0])})
		r.queueDownload(j)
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

func (r *runner) queueSearch(i int) {
	r.mu.Lock()
	r.live[i] = true
	r.mu.Unlock()
	r.searchQ <- i
}

func (r *runner) queueAlbum(rows []int) {
	r.mu.Lock()
	for _, i := range rows {
		r.live[i] = true // P works while the album is searched
	}
	r.mu.Unlock()
	r.albumQ <- rows
}

func (r *runner) queueDownload(j dlJob) {
	r.mu.Lock()
	r.live[j.row] = true
	r.mu.Unlock()
	r.dlQ <- j
}

// begin starts the job a worker took from a queue and returns its context,
// or parks it and returns false when its row is paused.
func (r *runner) begin(ctx context.Context, j dlJob) (context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused[j.row] {
		r.parked[j.row] = j
		delete(r.live, j.row)
		return nil, false
	}
	jctx, cancel := context.WithCancelCause(ctx)
	r.running[j.row] = cancel
	return jctx, true
}

// finish ends a job that begin started; j is what is left to do if it was
// stopped. It reports whether it was: interrupted (the run stops) or paused,
// in which case it is parked, or queued again if R came first. next keeps the
// row live for the download that follows its search.
func (r *runner) finish(ctx, jctx context.Context, j dlJob, next bool) bool {
	r.mu.Lock()
	cancel := r.running[j.row]
	delete(r.running, j.row)
	stopped := jctx.Err() != nil
	u, send := tui.Update{}, stopped
	switch {
	case !stopped:
		delete(r.paused, j.row) // P came too late: the job got done
		if !next {
			delete(r.live, j.row)
		}
	case ctx.Err() != nil:
		u = tui.Update{Row: j.row, Phase: tui.Waiting, Note: "interrupted"}
	case r.paused[j.row]:
		r.parked[j.row] = j
		delete(r.live, j.row)
		u = tui.Update{Row: j.row, Phase: tui.Paused, Note: "paused"}
	default:
		u, send = r.requeueLocked(j)
	}
	r.mu.Unlock()
	cancel(nil)
	if send {
		r.send(u)
	}
	return stopped
}

// requeueLocked queues a paused job again; r.mu must be held. The queues have
// room: each row is in at most one of them.
func (r *runner) requeueLocked(j dlJob) (tui.Update, bool) {
	if r.closed {
		return tui.Update{}, false
	}
	r.pending++
	r.live[j.row] = true
	if j.cands == nil {
		r.searchQ <- j.row
		return tui.Update{Row: j.row, Phase: tui.Waiting, Note: "resumed"}, true
	}
	r.dlQ <- j
	note := "resumed"
	if c := firstUsable(j.cands); c != nil {
		note = "found · " + quality(c)
	}
	return tui.Update{Row: j.row, Phase: tui.Found, Note: note}, true
}

// pause stops the work on rows (P in the table): queued rows are parked when
// a worker takes them, running searches and downloads are cancelled, and so
// is the transfer in slskd. Rows that are not queued or running are skipped.
func (r *runner) pause(rows []int) {
	var ups []tui.Update
	n := 0
	r.mu.Lock()
	for _, i := range rows {
		if r.paused[i] || !r.live[i] {
			continue
		}
		r.paused[i] = true
		n++
		if cancel, ok := r.running[i]; ok {
			cancel(source.ErrPaused) // finish shows it as paused
		} else {
			ups = append(ups, tui.Update{Row: i, Phase: tui.Paused, Note: "paused"})
		}
	}
	r.mu.Unlock()
	r.log.Printf("pause %d track(s)", n)
	for _, u := range ups {
		r.send(u)
	}
}

// resume queues paused rows again (enter on a paused row in the table).
func (r *runner) resume(rows []int) {
	var ups []tui.Update
	n := 0
	r.mu.Lock()
	for _, i := range rows {
		if !r.paused[i] {
			continue
		}
		delete(r.paused, i)
		n++
		if j, ok := r.parked[i]; ok {
			delete(r.parked, i)
			if u, ok := r.requeueLocked(j); ok {
				ups = append(ups, u)
			}
		} else if _, ok := r.running[i]; !ok {
			// Still in its queue: it runs when a worker takes it.
			ups = append(ups, tui.Update{Row: i, Phase: tui.Waiting, Note: "resumed"})
		} // else it is being stopped, and finish queues it again
	}
	r.mu.Unlock()
	r.log.Printf("resume %d track(s)", n)
	for _, u := range ups {
		r.send(u)
	}
}

// closeQueues must be called with r.mu held.
func (r *runner) closeQueues() {
	if !r.closed {
		r.closed = true
		close(r.searchQ)
		close(r.dlQ)
		close(r.albumQ)
	}
}

func (r *runner) search(ctx context.Context, i int) (dlJob, bool) {
	it := r.items[i]
	r.send(tui.Update{Row: i, Phase: tui.Searching, Note: "searching"})
	res := r.sources.Search(ctx, it.track)
	if ctx.Err() != nil {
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

// albumGroups groups the rows to search by album (same primary artist and
// album title). Albums with at least n such rows are returned; n <= 0 turns
// album downloads off.
func albumGroups(items []item, n int) [][]int {
	if n <= 0 {
		return nil
	}
	idx := map[string]int{}
	var groups [][]int
	for i, it := range items {
		if it.plan != planSearch || strings.TrimSpace(it.track.Album) == "" {
			continue
		}
		k := match.Normalize(match.PrimaryArtist(it.track.Artist)) + "\x00" + match.Normalize(match.BaseTitle(it.track.Album))
		g, ok := idx[k]
		if !ok {
			g = len(groups)
			idx[k] = g
			groups = append(groups, nil)
		}
		groups[g] = append(groups[g], i)
	}
	out := groups[:0]
	for _, g := range groups {
		if len(g) >= n {
			out = append(out, g)
		}
	}
	return out
}

// album searches the rows of one album as a peer folder (--album-threshold).
// When a folder holds enough of them, the whole folder is queued at the peer:
// its tracks in the input are downloaded like any other row, the rest of the
// folder (other tracks, cover, logs) in the background. Rows the folder does
// not hold are searched one by one.
func (r *runner) album(ctx context.Context, rows []int) {
	ts := make([]tracks.Track, len(rows))
	for k, i := range rows {
		ts[k] = r.items[i].track
		r.send(tui.Update{Row: i, Phase: tui.Searching, Note: "searching album"})
	}
	albums := r.sources.Albums()
	res := albums.SearchAlbum(ctx, ts, r.o.albumThreshold)
	if ctx.Err() != nil {
		r.mu.Lock()
		for _, i := range rows {
			delete(r.live, i)
		}
		r.mu.Unlock()
		for _, i := range rows {
			r.send(tui.Update{Row: i, Phase: tui.Waiting, Note: "interrupted"})
		}
		return
	}

	name := ts[0].Artist + " - " + ts[0].Album
	a := res.Album
	if a == nil {
		msg := ""
		if res.Err != nil {
			msg = " (" + res.Err.Error() + ")"
		}
		r.log.Printf("album    %s: no folder with %d+ of %d tracks, searching them one by one%s  queries=%q", name, r.o.albumThreshold, len(rows), msg, res.Queries)
	} else {
		r.log.Printf("album    %s: %d/%d tracks in %s, %d file(s)  queries=%q", name, a.Matched, len(rows), a.Where, a.Files, res.Queries)
		if err := albums.QueueAlbum(ctx, a); err != nil {
			r.log.Printf("album    %s: enqueue: %v", name, err) // the rows enqueue their own files
		}
		if err := r.store.Update(func(f *results.File) {
			for k, i := range rows {
				if res.Tracks[k].Status == results.Found {
					applySearch(f, r.items[i].key, res.Tracks[k])
				}
			}
		}); err != nil {
			r.log.Printf("saving state: %v", err)
		}
	}

	var jobs []dlJob
	var searches []int
	r.mu.Lock()
	paused := maps.Clone(r.paused) // rows paused meanwhile keep showing it; the workers park them
	r.mu.Unlock()
	for k, i := range rows {
		var u tui.Update
		if t := res.Tracks[k]; t.Status == results.Found {
			jobs = append(jobs, dlJob{row: i, cands: t.Candidates})
			u = tui.Update{Row: i, Phase: tui.Found, Note: "found · " + quality(&t.Candidates[0]) + " · album"}
		} else {
			searches = append(searches, i)
			u = tui.Update{Row: i, Phase: tui.Waiting, Note: "not in the album folder"}
		}
		if !paused[i] {
			r.send(u)
		}
	}
	extras := a != nil && a.Rest > 0
	n := len(jobs) + len(searches)
	if extras {
		n++
	}
	if !r.add(n) {
		return
	}
	for _, j := range jobs {
		r.queueDownload(j)
	}
	for _, i := range searches {
		r.queueSearch(i)
	}
	if extras {
		r.bg.Add(1)
		go func() {
			defer r.bg.Done()
			defer r.done(ctx)
			got, err := albums.FetchAlbumRest(ctx, a, r.lib.AlbumDir(ts[0]))
			if err != nil && ctx.Err() == nil {
				r.log.Printf("album    %s: %d of %d other file(s) downloaded: %v", name, got, a.Rest, err)
				return
			}
			r.log.Printf("album    %s: %d of %d other file(s) downloaded", name, got, a.Rest)
		}()
	}
}

// download tries the candidates of j. When ctx is cancelled it returns the
// candidates with the failed ones marked, to continue with later.
func (r *runner) download(ctx context.Context, j dlJob) []results.Candidate {
	it := r.items[j.row]
	r.send(tui.Update{Row: j.row, Phase: tui.Downloading, Note: "starting"})
	dest, cands, err := r.sources.Download(ctx, it.track, j.cands, func(p source.Progress) {
		r.send(progressUpdate(j.row, p))
	})
	if ctx.Err() != nil {
		return cands // slskd may still finish the transfer; the next run imports it
	}
	if err := r.store.Update(func(f *results.File) { applyDownload(f, it.key, dest, cands, err) }); err != nil {
		r.log.Printf("saving state: %v", err)
	}
	if err != nil {
		r.log.Printf("failed   %s: %v", it.track, err)
		r.send(tui.Update{Row: j.row, Phase: tui.Failed, Note: err.Error()})
		return nil
	}
	r.log.Printf("ok       %s -> %s", it.track, dest)
	note := ""
	if b := firstUsable(cands); b != nil {
		note = quality(b)
	}
	r.send(tui.Update{Row: j.row, Phase: tui.Done, Note: note})
	return nil
}

func progressUpdate(row int, p source.Progress) tui.Update {
	u := tui.Update{Row: row, Phase: tui.Downloading, Size: p.Size, Done: p.Transferred}
	peer := p.Peer
	if r := []rune(peer); len(r) > 16 { // keep the countdown visible in the note
		peer = string(r[:15]) + "…"
	}
	if p.Candidates > 1 {
		peer = fmt.Sprintf("%s (%d/%d)", p.Peer, p.Attempt, p.Candidates)
	}
	switch p.Stage {
	case source.StageWaitPeer:
		u.Note = "waiting for a free peer"
	case source.StageConnecting:
		u.Note = "requesting from " + peer
	case source.StageQueued:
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
	case source.StageTransferring, source.StageImporting:
		u.Bar = true
		if p.Stage == source.StageImporting {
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
	q := c.Ext
	if c.BitRate > 0 && !c.Lossless() {
		q = fmt.Sprintf("%s %d", c.Ext, c.BitRate)
	}
	if src := source.Of(*c); src != source.Soulseek {
		q += " · " + src
	}
	return q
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
	key := func(c results.Candidate) string { return source.Of(c) + "\x00" + c.Username + "\x00" + c.Filename }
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
