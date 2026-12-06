// Package tui renders the live track table: one row per track with a status
// icon, the title and a progress bar, plus a fixed summary footer.
package tui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Phase is the state of one track.
type Phase int

const (
	Waiting     Phase = iota // not started yet
	Searching                // search running
	Found                    // found, waiting for a download slot
	Downloading              // download attempt in flight
	Done                     // in the library
	Failed                   // every candidate failed, or an error
	NotFound                 // no match
	Review                   // only an uncertain match: downloaded with --include-review
	Paused                   // paused with P: nothing runs until enter resumes it
)

func (p Phase) terminal() bool { return p == Done || p == Failed || p == NotFound || p == Review }
func (p Phase) busy() bool     { return p == Searching || p == Downloading }

// pausable reports whether P can pause a track in this phase.
func (p Phase) pausable() bool { return !p.terminal() && p != Paused }

// Update changes the state of one row. Send it to the program (or Plain).
type Update struct {
	Row    int
	Phase  Phase
	Note   string // short dim hint shown on the right
	Bar    bool   // show a progress bar instead of the note
	Queued bool   // waiting in a peer's queue: s skips to the next peer
	Done   int64  // bytes transferred
	Size   int64  // total bytes
}

// Finished tells the view that all work stopped.
type Finished struct{ Interrupted bool }

type row struct {
	title      string
	phase      Phase
	note       string
	bar        bool
	queued     bool
	done, size int64
}

func (r *row) apply(u Update) {
	r.phase, r.note, r.bar, r.done, r.size, r.queued = u.Phase, u.Note, u.Bar, u.Done, u.Size, u.Queued
}

var (
	dim    = lipgloss.NewStyle().Faint(true)
	green  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	red    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	yellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	cyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	active = lipgloss.NewStyle().Bold(true)

	selectedRow = lipgloss.NewStyle().Reverse(true)
	markedRow   = lipgloss.NewStyle().Background(lipgloss.AdaptiveColor{Light: "254", Dark: "236"}) // fainter than the cursor
)

// Filter limits the table to tracks in one state.
type Filter int

const (
	ShowAll    Filter = iota
	ShowActive        // running or about to: waiting, searching, found or downloading
	ShowDone
	ShowReview // needs you: failed, not found, an uncertain match or paused (enter)
	filterCount
)

var filterNames = [filterCount]string{"all", "active", "done", "review"}

func (f Filter) String() string { return filterNames[f] }

func (f Filter) match(p Phase) bool {
	switch f {
	case ShowActive:
		return !p.terminal() && p != Paused
	case ShowDone:
		return p == Done
	case ShowReview:
		return p == Failed || p == NotFound || p == Review || p == Paused
	}
	return true
}

// Model is the bubbletea model of the track table.
type Model struct {
	rows          []row
	offset        int
	width, height int
	spin          spinner.Model
	bar           progress.Model
	start, end    time.Time
	stopping      bool
	interrupted   bool
	filter        Filter
	outputDir     string // opened with the o key
	logFile       string // opened with the l key
	logLabel      string // logFile as shown in the footer
	flash         string // short-lived message in the status line
	flashID       int    // which flash a flashExpired message clears
	cancel        func()
	retry         func(rows []int)     // searches the rows again; enter on failed rows
	include       func(rows []int)     // downloads uncertain matches; enter on review rows
	confirmQuit   bool                 // q pressed while downloading: waiting for y / n
	skip          func(rows []int) int // skips downloads queued at a peer; enter on queued rows
	sel           int                  // selected row (index into rows), -1 for none
	query         string               // full-text filter on titles, set with /
	editing       bool                 // typing the query: keys go to it
	help          bool                 // the key help window is open
	marked        []bool               // rows marked with space; actions apply to them
	pause         func(rows []int)     // pauses the rows; enables the P key
	resume        func(rows []int)     // resumes paused rows; enter on paused rows
}

// New builds the table. cancel is called when the user asks to stop.
func New(titles []string, cancel func()) Model {
	rows := make([]row, len(titles))
	for i, t := range titles {
		rows[i].title = t
	}
	return Model{
		rows:   rows,
		width:  80,
		height: 24,
		spin:   spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(cyan)),
		bar:    progress.New(progress.WithDefaultGradient(), progress.WithoutPercentage()),
		start:  time.Now(),
		cancel: cancel,
		sel:    -1,
	}
}

// WithOutputDir enables the o key, which opens dir in the file manager.
func (m Model) WithOutputDir(dir string) Model {
	m.outputDir = dir
	return m
}

// WithLogFile enables the l key, which opens the log file; label is how the
// path is shown in the footer.
func (m Model) WithLogFile(path, label string) Model {
	m.logFile, m.logLabel = path, label
	return m
}

// WithRetry makes enter retry failed tracks: retry gets the failed and not found rows, which
// are searched again. It is called from a goroutine, so it may block.
func (m Model) WithRetry(retry func(rows []int)) Model {
	m.retry = retry
	return m
}

// WithIncludeReview makes enter download uncertain matches: include gets the
// review rows. It is called from a goroutine, so it may block.
func (m Model) WithIncludeReview(include func(rows []int)) Model {
	m.include = include
	return m
}

func (m Model) rowsIn(p Phase) []int {
	var rows []int
	for i, r := range m.rows {
		if r.phase == p {
			rows = append(rows, i)
		}
	}
	return rows
}

// requeue marks rows as waiting again and returns the view to the running
// state if the work had finished; the idle time does not count.
func (m *Model) requeue(rows []int, note string) {
	for _, i := range rows {
		m.rows[i].phase, m.rows[i].note, m.rows[i].bar = Waiting, note, false
	}
	if len(rows) > 0 && !m.end.IsZero() {
		m.start = m.start.Add(time.Since(m.end))
		m.end, m.interrupted = time.Time{}, false
	}
	m.flash = ""
}

// WithPause enables P and makes enter resume: pause stops the work on the
// rows, which show as paused, and resume queues them again. Both are called from a
// goroutine, so they may block.
func (m Model) WithPause(pause, resume func(rows []int)) Model {
	m.pause, m.resume = pause, resume
	return m
}

// WithSkip makes enter skip peer queues: skip makes the downloads of rows
// (every download when rows is nil) that wait in a peer's queue move on to
// their next candidate, and returns how many did. It is called from a
// goroutine, so it may block.
func (m Model) WithSkip(skip func(rows []int) int) Model {
	m.skip = skip
	return m
}

type skippedMsg struct{ n int }

// quit stops the work on the first call and closes the table on the second, or
// at once when the work is over.
func (m Model) quit() (tea.Model, tea.Cmd) {
	if m.stopping || !m.end.IsZero() {
		return m, tea.Quit
	}
	m.stopping = true
	if m.cancel != nil {
		m.cancel()
	}
	return m, nil
}

// targets returns the rows that pass keep among the rows an action applies
// to: the chosen rows (marked and under the cursor), else every row. scoped
// tells that the action is limited to the chosen rows.
func (m Model) targets(keep func(row) bool) (rows []int, scoped bool) {
	scope := m.chosen()
	scoped = len(scope) > 0
	if !scoped {
		for i := range m.rows {
			scope = append(scope, i)
		}
	}
	for _, i := range scope {
		if keep(m.rows[i]) {
			rows = append(rows, i)
		}
	}
	return rows, scoped
}

// chosen returns the marked rows and the row under the cursor, in order.
func (m Model) chosen() []int {
	rows := m.markedRows()
	if sel := m.selected(); sel >= 0 && !slices.Contains(rows, sel) {
		rows = append(rows, sel)
		slices.Sort(rows)
	}
	return rows
}

func (m Model) markedRows() []int {
	var rows []int
	for i, on := range m.marked {
		if on {
			rows = append(rows, i)
		}
	}
	return rows
}

// scoped reports whether actions apply to the chosen rows rather than to all
// rows.
func (m Model) scoped() bool { return len(m.chosen()) > 0 }

// action is what enter does for a row, chosen by its state.
type action int

const (
	noAction  action = iota
	doRetry          // failed or not found: search again
	doInclude        // uncertain match: download it
	doResume         // paused: queue it again
	doSkip           // waiting in a peer's queue: try the next peer
)

// actionFor returns what enter does for r. Resuming and leaving a peer's
// queue are only done for the chosen rows (scoped): on all rows enter only
// retries and downloads uncertain matches. P pauses.
func (m Model) actionFor(r row, scoped bool) action {
	if m.stopping {
		return noAction
	}
	switch {
	case retryable(r) && m.retry != nil:
		return doRetry
	case r.phase == Review && m.include != nil:
		return doInclude
	case scoped && r.phase == Paused && m.resume != nil:
		return doResume
	case scoped && skippable(r) && m.skip != nil && m.end.IsZero():
		return doSkip
	}
	return noAction
}

// pauseRows pauses the chosen rows that wait or run, else all of them (P).
func (m Model) pauseRows() (tea.Model, tea.Cmd) {
	if m.pause == nil || m.stopping || !m.end.IsZero() {
		return m, nil
	}
	rows, scoped := m.targets(pausable)
	if len(rows) == 0 {
		if scoped {
			return m, m.setFlash("P: no selected track is waiting or running")
		}
		return m, nil
	}
	for _, i := range rows {
		if m.rows[i].phase.busy() {
			m.rows[i].note = "pausing…"
		}
	}
	pause := m.pause
	return m, func() tea.Msg { pause(rows); return nil }
}

func (m Model) canPause() bool {
	rows, _ := m.targets(pausable)
	return m.pause != nil && !m.stopping && m.end.IsZero() && len(rows) > 0
}

// enterRows groups the rows enter applies to by action.
func (m Model) enterRows() (by map[action][]int, scoped bool) {
	scoped = m.scoped()
	rows, _ := m.targets(func(r row) bool { return m.actionFor(r, scoped) != noAction })
	by = map[action][]int{}
	for _, i := range rows {
		a := m.actionFor(m.rows[i], scoped)
		by[a] = append(by[a], i)
	}
	return by, scoped
}

// enter does the next step for each target row: retries failed and not found
// tracks, downloads uncertain matches, resumes paused tracks, moves downloads
// queued at a peer on to the next peer.
func (m Model) enter() (tea.Model, tea.Cmd) {
	by, scoped := m.enterRows()
	if len(by) == 0 {
		if scoped && !m.stopping {
			return m, m.setFlash("enter: nothing to do for the selected track(s)")
		}
		return m, nil
	}
	var cmds []tea.Cmd
	if rows := by[doRetry]; len(rows) > 0 {
		m.requeue(rows, "retry queued")
		retry := m.retry
		cmds = append(cmds, func() tea.Msg { retry(rows); return nil })
	}
	if rows := by[doInclude]; len(rows) > 0 {
		m.requeue(rows, "download queued")
		include := m.include
		cmds = append(cmds, func() tea.Msg { include(rows); return nil })
	}
	if rows := by[doResume]; len(rows) > 0 {
		m.requeue(rows, "resume queued")
		resume := m.resume
		cmds = append(cmds, func() tea.Msg { resume(rows); return nil })
	}
	if rows := by[doSkip]; len(rows) > 0 {
		skip := m.skip
		cmds = append(cmds, func() tea.Msg { return skippedMsg{skip(rows)} })
	}
	return m, tea.Batch(cmds...)
}

func retryable(r row) bool { return r.phase == Failed || r.phase == NotFound }
func skippable(r row) bool { return r.phase == Downloading && r.queued }
func pausable(r row) bool  { return r.phase.pausable() }

// openPath opens a folder in the file manager or a file in its default app;
// a var for tests.
var openPath = func(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("explorer", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return cmd.Run()
}

func openCmd(path string, dir bool) tea.Cmd {
	return func() tea.Msg {
		if dir {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return openedMsg{path, err}
			}
		}
		return openedMsg{path, openPath(path)}
	}
}

// flashFor is how long a flash message stays in the status line.
var flashFor = 5 * time.Second

type flashExpired struct{ id int }

// setFlash shows msg in the status line for flashFor.
func (m *Model) setFlash(msg string) tea.Cmd {
	m.flashID++
	m.flash = msg
	id := m.flashID
	return tea.Tick(flashFor, func(time.Time) tea.Msg { return flashExpired{id} })
}

type openedMsg struct {
	path string
	err  error
}

func (m Model) Init() tea.Cmd { return m.spin.Tick }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		if m.confirmQuit {
			switch msg.String() {
			case "y", "Y":
				m.confirmQuit = false
				return m.quit()
			case "n", "N", "esc":
				m.confirmQuit = false
			case "ctrl+c":
				m.confirmQuit = false
				return m.quit()
			}
			return m, nil
		}
		if m.editing {
			return m.editQuery(msg)
		}
		if m.help {
			switch msg.String() {
			case "?", "esc", "q":
				m.help = false
			case "ctrl+c":
				return m.quit()
			}
			return m, nil
		}
		switch msg.String() {
		case "?":
			m.help = true
		case "/":
			m.editing = true
		case "up", "k":
			m.moveCursor(-1)
		case "down", "j":
			m.moveCursor(1)
		case "shift+up", "K":
			m.extendMarks(-1)
		case "shift+down", "J":
			m.extendMarks(1)
		case "[", "ctrl+u", "pgup":
			m.page(-1)
		case "]", "ctrl+d", "pgdown":
			m.page(1)
		case "home", "g":
			m.jump(false)
		case "end", "G":
			m.jump(true)
		case "tab":
			m.setFilter((m.filter + 1) % filterCount)
		case "shift+tab":
			m.setFilter((m.filter + filterCount - 1) % filterCount)
		case " ":
			m.toggleMark()
		case "P":
			return m.pauseRows()
		case "A":
			m.markAll()
		case "enter":
			return m.enter()
		case "o":
			if m.outputDir != "" {
				return m, openCmd(m.outputDir, true)
			}
		case "l":
			if m.logFile != "" {
				return m, openCmd(m.logFile, false)
			}
		case "q", "esc":
			if msg.String() == "esc" && (m.sel >= 0 || len(m.markedRows()) > 0) {
				m.sel, m.marked = -1, nil
				break
			}
			if msg.String() == "esc" && m.query != "" {
				m.query, m.offset = "", 0
				break
			}
			if len(m.rowsIn(Downloading)) > 0 {
				m.confirmQuit = true
				break
			}
			return m.quit()
		case "ctrl+c":
			return m.quit()
		}
		m.clamp()
	case openedMsg:
		if msg.err != nil {
			return m, m.setFlash("cannot open " + msg.path + ": " + msg.err.Error())
		}
	case skippedMsg:
		if msg.n == 0 {
			return m, m.setFlash("nothing is queued at a peer")
		}
		if msg.n == 1 {
			return m, m.setFlash("skipped 1 queued download, trying the next peer")
		}
		return m, m.setFlash(fmt.Sprintf("skipped %d queued download(s), trying the next peer", msg.n))
	case flashExpired:
		if msg.id == m.flashID {
			m.flash = ""
		}
	case Update:
		if msg.Row >= 0 && msg.Row < len(m.rows) {
			m.rows[msg.Row].apply(msg)
		}
		if msg.Row == m.sel && m.selected() < 0 {
			m.sel = -1 // the row left the filter
		}
	case Finished:
		m.end, m.interrupted = time.Now(), msg.Interrupted || m.stopping
		for i := range m.rows {
			if !m.rows[i].phase.terminal() && m.rows[i].phase != Waiting && m.rows[i].phase != Paused {
				m.rows[i].phase, m.rows[i].note, m.rows[i].bar = Waiting, "interrupted", false
			}
		}
		// Stay open to browse the results, unless the user already asked to leave.
		if m.stopping || msg.Interrupted {
			return m, tea.Quit
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	}
	return m, nil
}

// editQuery handles a key while the search query is typed: the table is
// filtered as you type, enter keeps the filter, esc drops it.
func (m Model) editQuery(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.query
	switch msg.Type {
	case tea.KeyEnter:
		m.editing = false
		q = strings.TrimSpace(q)
	case tea.KeyEsc:
		m.editing, q = false, ""
	case tea.KeyCtrlC:
		m.editing = false
		return m.quit()
	case tea.KeyBackspace:
		if r := []rune(q); len(r) > 0 {
			q = string(r[:len(r)-1])
		}
	case tea.KeyCtrlW:
		q = strings.TrimRightFunc(q, unicode.IsSpace)
		q = q[:strings.LastIndexFunc(q, unicode.IsSpace)+1]
	case tea.KeyCtrlU:
		q = ""
	case tea.KeySpace:
		q += " "
	case tea.KeyRunes:
		q += strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' ' // a pasted newline
			}
			return r
		}, string(msg.Runes))
	case tea.KeyUp:
		m.offset--
	case tea.KeyDown:
		m.offset++
	case tea.KeyPgUp:
		m.offset -= m.listHeight()
	case tea.KeyPgDown:
		m.offset += m.listHeight()
	}
	if q != m.query {
		m.query, m.offset = q, 0
		m.follow()
	}
	m.clamp()
	return m, nil
}

// selected returns the selected row, or -1 when none is selected or it is
// hidden by the filters.
func (m Model) selected() int {
	if m.sel < 0 || m.sel >= len(m.rows) || !m.shown(m.sel) {
		return -1
	}
	return m.sel
}

// shown reports whether row i passes the filters.
func (m Model) shown(i int) bool {
	words := strings.Fields(strings.ToLower(m.query))
	return m.filter.match(m.rows[i].phase) && containsAll(strings.ToLower(m.rows[i].title), words)
}

// moveCursor moves the selection by d visible rows; the first move selects
// the top (down) or bottom (up) row on screen.
func (m *Model) moveCursor(d int) {
	vis := m.visible()
	if len(vis) == 0 {
		return
	}
	pos := slices.Index(vis, m.selected())
	switch {
	case pos < 0 && d > 0:
		pos = m.offset
	case pos < 0:
		pos = m.offset + m.listHeight() - 1
	default:
		pos += d
	}
	pos = max(0, min(pos, len(vis)-1))
	m.sel = vis[pos]
	m.reveal(pos)
}

// toggleMark marks or unmarks the selected row; with no selection it selects
// the top row on screen first.
func (m *Model) toggleMark() {
	if m.selected() < 0 {
		m.moveCursor(1)
	}
	sel := m.selected()
	if sel < 0 {
		return
	}
	marked := make([]bool, len(m.rows)) // a copy: earlier models keep theirs
	copy(marked, m.marked)
	marked[sel] = !marked[sel]
	m.marked = marked
}

// extendMarks marks the selected row, moves the selection by d and marks the
// new row too, like shift+arrows in a file manager.
func (m *Model) extendMarks(d int) {
	marked := make([]bool, len(m.rows)) // a copy: earlier models keep theirs
	copy(marked, m.marked)
	if sel := m.selected(); sel >= 0 {
		marked[sel] = true
		m.moveCursor(d)
	} else {
		m.moveCursor(1) // the first move selects the top row on screen
	}
	if sel := m.selected(); sel >= 0 {
		marked[sel] = true
	}
	m.marked = marked
}

// markAll marks every shown row, or unmarks them when all are marked already.
func (m *Model) markAll() {
	vis := m.visible()
	if len(vis) == 0 {
		return
	}
	marked := make([]bool, len(m.rows)) // a copy: earlier models keep theirs
	copy(marked, m.marked)
	all := true
	for _, i := range vis {
		all = all && marked[i]
	}
	for _, i := range vis {
		marked[i] = !all
	}
	m.marked = marked
}

// page scrolls by a screen, moving the selection along if there is one.
func (m *Model) page(d int) {
	if m.selected() >= 0 {
		m.moveCursor(d * m.listHeight())
		return
	}
	m.offset += d * m.listHeight()
}

// jump goes to the top or the bottom of the table, with the selection if
// there is one.
func (m *Model) jump(end bool) {
	vis := m.visible()
	m.offset = 0
	if end {
		m.offset = len(vis)
	}
	if m.selected() >= 0 && len(vis) > 0 {
		m.sel = vis[0]
		if end {
			m.sel = vis[len(vis)-1]
		}
	}
}

func (m *Model) setFilter(f Filter) {
	m.filter, m.offset = f, 0
	m.follow()
}

// follow keeps the selection on screen after the filters changed, or drops
// it when its row is filtered out.
func (m *Model) follow() {
	if m.sel < 0 {
		return
	}
	if pos := slices.Index(m.visible(), m.sel); pos >= 0 {
		m.reveal(pos)
	} else {
		m.sel = -1
	}
}

// reveal scrolls so that the visible row at pos is on screen.
func (m *Model) reveal(pos int) {
	m.offset = max(min(m.offset, pos), pos-m.listHeight()+1)
}

const footerLines = 3 // separator, summary, status

// visible returns the indices of the rows that pass the filter and contain
// every word of the search query, in any order and case.
func (m Model) visible() []int {
	words := strings.Fields(strings.ToLower(m.query))
	vis := make([]int, 0, len(m.rows))
	for i, r := range m.rows {
		if m.filter.match(r.phase) && containsAll(strings.ToLower(r.title), words) {
			vis = append(vis, i)
		}
	}
	return vis
}

func containsAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

func (m Model) listHeight() int {
	return max(1, min(len(m.visible()), m.height-footerLines))
}

func (m *Model) clamp() {
	m.offset = max(0, min(m.offset, len(m.visible())-m.listHeight()))
}

func (m Model) View() string {
	m.clamp()
	w := max(m.width-1, 20) // never touch the last column: avoids wrapping
	if m.help {
		return m.helpView(w)
	}
	var b strings.Builder
	h := m.listHeight()
	vis := m.visible()
	idxW := len(fmt.Sprint(len(m.rows)))
	for j := m.offset; j < m.offset+h && j < len(vis); j++ {
		b.WriteString(m.renderRow(vis[j], idxW, w))
		b.WriteByte('\n')
	}
	if len(vis) == 0 {
		empty := fmt.Sprintf("no tracks: %s (tab - change filter)", m.filter)
		if m.query != "" {
			empty = fmt.Sprintf("no tracks match %q, filter: %s (esc - clear search)", m.query, m.filter)
		}
		b.WriteString(dim.Render(empty))
		b.WriteByte('\n')
	}
	// Pin the footer to the bottom of the terminal.
	shown := max(1, min(h, len(vis)-m.offset))
	b.WriteString(strings.Repeat("\n", max(0, m.height-footerLines-shown)))
	b.WriteString(dim.Render(strings.Repeat("─", w)))
	b.WriteByte('\n')
	elapsed := time.Since(m.start)
	if !m.end.IsZero() {
		elapsed = m.end.Sub(m.start)
	}
	b.WriteString(ansi.Truncate(Summary(m.phases(), elapsed), w, "…"))
	b.WriteByte('\n')
	if m.editing {
		prompt := "/" + m.query
		if over := textWidth(prompt) + 1 - w/2; over > 0 {
			prompt = "…" + truncateLeft(prompt, over+1) // keep the end in sight
		}
		b.WriteString(active.Render(prompt+"█") +
			ansi.Truncate(dim.Render(" type to search · enter - keep · esc - clear"), w-textWidth(prompt)-1, "…"))
	} else if m.confirmQuit {
		b.WriteString(yellow.Bold(true).Render(ansi.Truncate(m.confirmLine(), w, "…")))
	} else {
		b.WriteString(ansi.Truncate(m.statusLine(len(vis), h), w, "…"))
	}
	return b.String()
}

func (m Model) confirmLine() string {
	what := "stop"
	if m.stopping {
		what = "quit now"
	}
	return fmt.Sprintf("%d download(s) in progress — %s? y - yes · n/esc - no", len(m.rowsIn(Downloading)), what)
}

// statusLine tells the state of the run and what limits the table; the keys
// are in the help window (?). n is the number of visible rows, h how many fit.
func (m Model) statusLine(n, h int) string {
	var parts []string
	if m.flash != "" {
		parts = append(parts, m.flash) // first, so it is not truncated
	}
	switch {
	case !m.end.IsZero() && m.interrupted:
		parts = append(parts, "stopped — run again to continue", "q - quit")
	case !m.end.IsZero() && len(m.rowsIn(Paused)) > 0:
		parts = append(parts, "paused", "q - quit")
	case !m.end.IsZero():
		parts = append(parts, "finished", "q - quit")
	case m.stopping:
		parts = append(parts, "stopping… (q - quit now)")
	default:
		parts = append(parts, "q - stop")
	}
	for i := range parts {
		parts[i] = dim.Render(parts[i])
	}
	if m.filter != ShowAll {
		parts = append(parts, dim.Render("filter: ")+active.Render(m.filter.String()))
	}
	if m.query != "" {
		parts = append(parts, dim.Render("search: ")+active.Render(fmt.Sprintf("%q", m.query)))
	}
	if n := len(m.rowsIn(Paused)); n > 0 {
		parts = append(parts, yellow.Render(fmt.Sprintf("%d paused", n)))
	}
	marked, sel := m.markedRows(), m.selected()
	switch {
	case len(marked) > 0 && sel >= 0 && !slices.Contains(marked, sel):
		parts = append(parts, dim.Render(fmt.Sprintf("%d marked + track %d", len(marked), sel+1)))
	case len(marked) > 0:
		parts = append(parts, dim.Render(fmt.Sprintf("%d marked", len(marked))))
	case sel >= 0:
		parts = append(parts, dim.Render(fmt.Sprintf("track %d selected", sel+1)))
	}
	if m.query != "" || m.selected() >= 0 || len(m.markedRows()) > 0 {
		parts = append(parts, dim.Render("esc - clear"))
	}
	if n > h {
		parts = append(parts, dim.Render(fmt.Sprintf("rows %d–%d of %d", m.offset+1, m.offset+h, n)))
	}
	parts = append(parts, dim.Render("? - help"))
	return strings.Join(parts, dim.Render(" · "))
}

type helpKey struct {
	keys, desc string
	on         bool // does something now; the others are dimmed
}

type helpGroup struct {
	title string
	keys  []helpKey
}

// helpGroups lists the keys by purpose. Keys of features that are not set up
// (no retry callback, say) are left out.
func (m Model) helpGroups() []helpGroup {
	sel := m.selected() >= 0
	filters := make([]string, filterCount)
	for f := range filterCount {
		filters[f] = f.String()
		if f == m.filter {
			filters[f] = active.Render(filters[f])
		}
	}
	nav := helpGroup{"Move", []helpKey{
		{"↑/↓ j/k", "select a track", len(m.visible()) > 0},
		{"space", "mark / unmark the track, to act on several", len(m.visible()) > 0},
		{"⇧↑/↓ J/K", "mark tracks while moving up / down", len(m.visible()) > 0},
		{"A", "mark all shown tracks (again: unmark them)", len(m.visible()) > 0},
		{"g/G", "first / last track", len(m.visible()) > 0},
		{"[/] ^u/^d", "page up / down (also PgUp/PgDn)", true},
		{"esc", "unmark and unselect, then clear the search", sel || len(m.markedRows()) > 0 || m.query != ""},
	}}
	show := helpGroup{"Show", []helpKey{
		{"/", "search titles (enter keeps, esc clears)", true},
		{"tab/⇧tab", "filter: " + strings.Join(filters, " · "), true},
	}}
	chosen := m.chosen()
	title := "On all tracks, or the marked ones and the cursor"
	switch {
	case len(chosen) > 1:
		title = fmt.Sprintf("On %d chosen tracks (esc - all tracks)", len(chosen))
		sel = true
	case len(chosen) == 1:
		title = fmt.Sprintf("On track %d (esc - all tracks)", chosen[0]+1)
		sel = true
	}
	act := helpGroup{title: title}
	by, _ := m.enterRows()
	steps := []struct {
		a    action
		set  bool
		desc string
	}{
		{doRetry, m.retry != nil, "failed / not found → search again"},
		{doInclude, m.include != nil, "uncertain match → download"},
		{doResume, m.resume != nil && sel, "paused → resume"},
		{doSkip, m.skip != nil && sel, "queued at a peer → try other peers"},
	}
	var lines []helpKey
	for _, st := range steps {
		if st.set {
			lines = append(lines, helpKey{"", "  " + st.desc, len(by[st.a]) > 0})
		}
	}
	if len(lines) > 0 {
		d := "act on all tracks:"
		if sel {
			d = "act on each track by its state:"
		}
		act.keys = append(act.keys, helpKey{"enter", d, len(by) > 0})
		act.keys = append(act.keys, lines...)
	}
	if m.pause != nil {
		d := "pause all waiting and running tracks"
		if sel {
			d = "pause the chosen tracks"
		}
		act.keys = append(act.keys, helpKey{"P", d, m.canPause()})
	}
	other := helpGroup{title: "Other"}
	if m.outputDir != "" {
		other.keys = append(other.keys, helpKey{"o", "open " + m.outputDir, true})
	}
	if m.logFile != "" {
		other.keys = append(other.keys, helpKey{"l", "open the log " + m.logLabel, true})
	}
	q := "stop the run (asks if downloading)"
	switch {
	case !m.end.IsZero():
		q = "quit"
	case m.stopping:
		q = "quit now"
	}
	other.keys = append(other.keys, helpKey{"q", q, true})
	groups := []helpGroup{nav, show}
	if len(act.keys) > 0 {
		groups = append(groups, act)
	}
	return append(groups, other)
}

// helpView draws the key help as a box in the middle of the screen.
func (m Model) helpView(w int) string {
	groups := m.helpGroups()
	keyW := 0
	for _, g := range groups {
		for _, k := range g.keys {
			keyW = max(keyW, ansi.StringWidth(k.keys))
		}
	}
	lines := []string{active.Render("Keys")}
	for _, g := range groups {
		lines = append(lines, "", active.Render(g.title))
		for _, k := range g.keys {
			line := fillRight(k.keys, keyW) + "  " + k.desc
			if !k.on {
				line = dim.Render(line)
			}
			lines = append(lines, line)
		}
	}
	lines = append(lines, "", dim.Render("? or esc - close"))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], w-4, "…") // room for the border and padding
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1).Render(strings.Join(lines, "\n"))
	out := strings.Split(lipgloss.Place(w, m.height, lipgloss.Center, lipgloss.Center, box), "\n")
	if len(out) > m.height {
		out = out[:max(1, m.height)] // a small terminal shows the top
	}
	return strings.Join(out, "\n")
}

func (m Model) phases() []Phase {
	ps := make([]Phase, len(m.rows))
	for i, r := range m.rows {
		ps[i] = r.phase
	}
	return ps
}

func (m Model) renderRow(i, idxW, w int) string {
	line := m.rowLine(i, idxW, w)
	switch {
	case i == m.sel:
		return selectedRow.Render(fillRight(ansi.Strip(line), w))
	case i < len(m.marked) && m.marked[i]:
		return markedRow.Render(fillRight(ansi.Strip(line), w))
	}
	return line
}

func (m Model) rowLine(i, idxW, w int) string {
	r := m.rows[i]
	prefix := fmt.Sprintf("%*d. ", idxW, i+1)

	var icon string
	switch {
	case r.phase.busy():
		icon = m.spin.View()
	case r.phase == Done:
		icon = green.Render("✓")
	case r.phase == Failed:
		icon = red.Render("✗")
	case r.phase == NotFound || r.phase == Review:
		icon = yellow.Render("?")
	case r.phase == Found:
		icon = cyan.Render("•")
	case r.phase == Paused:
		icon = yellow.Render("‖")
	default:
		icon = dim.Render("·")
	}

	// Right column: progress bar while transferring, otherwise a dim note.
	right := min(46, w*2/5)
	if right < 12 {
		right = 0
	}
	titleW := max(w-ansi.StringWidth(prefix)-2-1-right, 8)
	title := fillRight(truncate(r.title, titleW, "…"), titleW)
	if r.phase == Waiting {
		title = dim.Render(title)
	}
	line := prefix + icon + " " + title
	if right == 0 {
		return line
	}

	var tail string
	if r.bar && r.size > 0 {
		pct := float64(r.done) / float64(r.size)
		// Fixed-width text so every bar has the same length.
		info := fmt.Sprintf(" %3d%% %5s/%-5s", int(pct*100), human(r.done), human(r.size))
		bw := right - ansi.StringWidth(info)
		if bw >= 6 {
			m.bar.Width = bw
			tail = m.bar.ViewAs(pct) + dim.Render(info)
		} else {
			tail = dim.Render(ansi.Truncate(info, right, "…"))
		}
	} else if r.note != "" {
		note := truncate(r.note, right, "…")
		if r.phase == Failed {
			tail = red.Faint(true).Render(note)
		} else {
			tail = dim.Render(note)
		}
	}
	return line + " " + tail
}

// Report prints the outcome after the full-screen table is closed: the summary
// line and the tracks that need attention.
func (m Model) Report(w io.Writer) {
	elapsed := m.end.Sub(m.start)
	if m.end.IsZero() {
		elapsed = time.Since(m.start)
	}
	for _, sec := range []struct {
		phase Phase
		name  string
	}{{Failed, "Failed"}, {Review, "Review (download with --include-review)"}, {NotFound, "Not found"}} {
		var lines []string
		for i, r := range m.rows {
			if r.phase == sec.phase {
				l := fmt.Sprintf("  %d. %s", i+1, r.title)
				if r.note != "" {
					l += "  (" + r.note + ")"
				}
				lines = append(lines, l)
			}
		}
		if len(lines) > 0 {
			fmt.Fprintf(w, "%s:\n%s\n", sec.name, strings.Join(lines, "\n"))
		}
	}
	fmt.Fprintln(w, Summary(m.phases(), elapsed))
	if m.interrupted {
		fmt.Fprintln(w, "stopped — run again to continue")
	}
}

// Summary is the footer line: totals and elapsed time.
func Summary(phases []Phase, elapsed time.Duration) string {
	var done, failed, review, missing, paused int
	for _, p := range phases {
		switch p {
		case Paused:
			paused++
		case Done:
			done++
		case Failed:
			failed++
		case Review:
			review++
		case NotFound:
			missing++
		}
	}
	s := fmt.Sprintf("Total: %d/%d, Downloaded: %d, Failed: %d, Review: %d, Not found: %d",
		done+failed+review+missing, len(phases), done, failed, review, missing)
	if paused > 0 {
		s += fmt.Sprintf(", Paused: %d", paused)
	}
	return s + ", Time elapsed: " + clock(elapsed)
}

func clock(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

func human(n int64) string {
	const mb = 1 << 20
	switch {
	case n >= 1000*mb:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 100*mb:
		return fmt.Sprintf("%dM", n/mb)
	case n >= mb/10:
		return fmt.Sprintf("%.1fM", float64(n)/mb)
	default:
		return fmt.Sprintf("%dK", n>>10)
	}
}

// Plain prints one line per finished track; used when stdout is not a terminal.
type Plain struct {
	mu     sync.Mutex
	w      io.Writer
	rows   []row
	start  time.Time
	closed int
}

func NewPlain(w io.Writer, titles []string) *Plain {
	p := &Plain{w: w, rows: make([]row, len(titles)), start: time.Now()}
	for i, t := range titles {
		p.rows[i].title = t
	}
	return p
}

// Send mirrors tea.Program.Send.
func (p *Plain) Send(msg any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch msg := msg.(type) {
	case Update:
		r := &p.rows[msg.Row]
		was := r.phase.terminal()
		r.apply(msg)
		if !was && r.phase.terminal() {
			p.closed++
			icon := map[Phase]string{Done: "✓", Failed: "✗", NotFound: "?", Review: "?"}[r.phase]
			line := fmt.Sprintf("[%d/%d] %s %s", p.closed, len(p.rows), icon, r.title)
			if r.note != "" {
				line += "  (" + r.note + ")"
			}
			fmt.Fprintln(p.w, line)
		}
	case Finished:
		ps := make([]Phase, len(p.rows))
		for i, r := range p.rows {
			ps[i] = r.phase
		}
		fmt.Fprintln(p.w, strings.Repeat("-", 60))
		fmt.Fprintln(p.w, Summary(ps, time.Since(p.start)))
	}
}
