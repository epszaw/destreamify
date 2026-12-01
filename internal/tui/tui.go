// Package tui renders the live track table: one row per track with a status
// icon, the title and a progress bar, plus a fixed summary footer.
package tui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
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
	NotFound                 // no (confident) match
)

func (p Phase) terminal() bool { return p == Done || p == Failed || p == NotFound }
func (p Phase) busy() bool     { return p == Searching || p == Downloading }

// Update changes the state of one row. Send it to the program (or Plain).
type Update struct {
	Row   int
	Phase Phase
	Note  string // short dim hint shown on the right
	Bar   bool   // show a progress bar instead of the note
	Done  int64  // bytes transferred
	Size  int64  // total bytes
}

// Finished tells the view that all work stopped.
type Finished struct{ Interrupted bool }

type row struct {
	title      string
	phase      Phase
	note       string
	bar        bool
	done, size int64
}

func (r *row) apply(u Update) {
	r.phase, r.note, r.bar, r.done, r.size = u.Phase, u.Note, u.Bar, u.Done, u.Size
}

var (
	dim    = lipgloss.NewStyle().Faint(true)
	green  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	red    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	yellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	cyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	active = lipgloss.NewStyle().Bold(true)
)

// Filter limits the table to tracks in one state.
type Filter int

const (
	ShowAll        Filter = iota
	ShowSearch            // search running
	ShowInProgress        // found and waiting for a slot, or downloading
	ShowDone
	ShowFailed
	ShowNotFound
	filterCount
)

var filterNames = [filterCount]string{"all", "search", "in progress", "done", "failed", "not found"}

func (f Filter) String() string { return filterNames[f] }

func (f Filter) match(p Phase) bool {
	switch f {
	case ShowSearch:
		return p == Searching
	case ShowInProgress:
		return p == Found || p == Downloading
	case ShowDone:
		return p == Done
	case ShowFailed:
		return p == Failed
	case ShowNotFound:
		return p == NotFound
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
	flash         string // short-lived message in the status line
	cancel        func()
	hint          string
}

// New builds the table. cancel is called when the user asks to stop; hint is
// shown in the footer (e.g. the log file path).
func New(titles []string, cancel func(), hint string) Model {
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
		hint:   hint,
	}
}

// WithOutputDir enables the o key, which opens dir in the file manager.
func (m Model) WithOutputDir(dir string) Model {
	m.outputDir = dir
	return m
}

// openDir opens a directory in the system file manager; a var for tests.
var openDir = func(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", dir)
	case "windows":
		cmd = exec.Command("explorer", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	return cmd.Run()
}

type openedMsg struct{ err error }

func (m Model) Init() tea.Cmd { return m.spin.Tick }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "up", "k":
			m.offset--
		case "down", "j":
			m.offset++
		case "[", "pgup":
			m.offset -= m.listHeight()
		case "]", "pgdown", " ":
			m.offset += m.listHeight()
		case "home", "g":
			m.offset = 0
		case "end", "G":
			m.offset = len(m.rows)
		case "f":
			m.filter = (m.filter + 1) % filterCount
			m.offset = 0
		case "o":
			if m.outputDir != "" {
				dir := m.outputDir
				return m, func() tea.Msg { return openedMsg{openDir(dir)} }
			}
		case "q", "ctrl+c", "esc":
			if m.stopping || !m.end.IsZero() {
				return m, tea.Quit
			}
			m.stopping = true
			if m.cancel != nil {
				m.cancel()
			}
		}
		m.clamp()
	case openedMsg:
		m.flash = ""
		if msg.err != nil {
			m.flash = "cannot open " + m.outputDir + ": " + msg.err.Error()
		}
	case Update:
		if msg.Row >= 0 && msg.Row < len(m.rows) {
			m.rows[msg.Row].apply(msg)
		}
	case Finished:
		m.end, m.interrupted = time.Now(), msg.Interrupted || m.stopping
		for i := range m.rows {
			if !m.rows[i].phase.terminal() && m.rows[i].phase != Waiting {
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

const footerLines = 4 // separator, summary, keys, status

// visible returns the indices of the rows that pass the filter.
func (m Model) visible() []int {
	vis := make([]int, 0, len(m.rows))
	for i, r := range m.rows {
		if m.filter.match(r.phase) {
			vis = append(vis, i)
		}
	}
	return vis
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
	var b strings.Builder
	h := m.listHeight()
	vis := m.visible()
	idxW := len(fmt.Sprint(len(m.rows)))
	for j := m.offset; j < m.offset+h && j < len(vis); j++ {
		b.WriteString(m.renderRow(vis[j], idxW, w))
		b.WriteByte('\n')
	}
	if len(vis) == 0 {
		b.WriteString(dim.Render(fmt.Sprintf("no tracks: %s (f to change)", m.filter)))
		b.WriteByte('\n')
	}
	b.WriteString(dim.Render(strings.Repeat("─", w)))
	b.WriteByte('\n')
	elapsed := time.Since(m.start)
	if !m.end.IsZero() {
		elapsed = m.end.Sub(m.start)
	}
	b.WriteString(runewidth.Truncate(Summary(m.phases(), elapsed), w, "…"))
	b.WriteByte('\n')
	b.WriteString(ansi.Truncate(m.keysLine(len(vis), h), w, "…"))
	b.WriteByte('\n')
	b.WriteString(dim.Render(runewidth.Truncate(m.statusLine(), w, "…")))
	return b.String()
}

// keysLine explains scrolling and the filter; the active filter is highlighted.
func (m Model) keysLine(n, h int) string {
	var parts []string
	if n > h {
		parts = append(parts, dim.Render(fmt.Sprintf("rows %d–%d of %d", m.offset+1, m.offset+h, n)))
	}
	parts = append(parts, dim.Render("[ - PgUp, ] - PgDown"))
	opts := make([]string, filterCount)
	for f := range filterCount {
		if f == m.filter {
			opts[f] = active.Render(f.String())
		} else {
			opts[f] = dim.Render(f.String())
		}
	}
	parts = append(parts, dim.Render("f - show [")+strings.Join(opts, dim.Render("|"))+dim.Render("] only"))
	return strings.Join(parts, dim.Render(" · "))
}

func (m Model) statusLine() string {
	var parts []string
	switch {
	case !m.end.IsZero() && m.interrupted:
		parts = append(parts, "stopped — run again to continue", "q quit")
	case !m.end.IsZero():
		parts = append(parts, "finished", "q quit")
	case m.stopping:
		parts = append(parts, "stopping… (q again to quit now)")
	default:
		parts = append(parts, "q stop")
	}
	if m.outputDir != "" {
		parts = append(parts, "o - open "+m.outputDir)
	}
	if m.hint != "" {
		parts = append(parts, m.hint)
	}
	if m.flash != "" {
		parts = append([]string{m.flash}, parts...) // first, so it is not truncated
	}
	return strings.Join(parts, " · ")
}

func (m Model) phases() []Phase {
	ps := make([]Phase, len(m.rows))
	for i, r := range m.rows {
		ps[i] = r.phase
	}
	return ps
}

func (m Model) renderRow(i, idxW, w int) string {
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
	case r.phase == NotFound:
		icon = yellow.Render("?")
	case r.phase == Found:
		icon = cyan.Render("•")
	default:
		icon = dim.Render("·")
	}

	// Right column: progress bar while transferring, otherwise a dim note.
	right := min(46, w*2/5)
	if right < 12 {
		right = 0
	}
	titleW := max(w-runewidth.StringWidth(prefix)-2-1-right, 8)
	title := runewidth.FillRight(runewidth.Truncate(r.title, titleW, "…"), titleW)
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
		bw := right - runewidth.StringWidth(info)
		if bw >= 6 {
			m.bar.Width = bw
			tail = m.bar.ViewAs(pct) + dim.Render(info)
		} else {
			tail = dim.Render(runewidth.Truncate(info, right, "…"))
		}
	} else if r.note != "" {
		note := runewidth.Truncate(r.note, right, "…")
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
	}{{Failed, "Failed"}, {NotFound, "Not found"}} {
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
	var done, failed, missing int
	for _, p := range phases {
		switch p {
		case Done:
			done++
		case Failed:
			failed++
		case NotFound:
			missing++
		}
	}
	return fmt.Sprintf("Total: %d/%d, Downloaded: %d, Failed: %d, Not found: %d, Time elapsed: %s",
		done+failed+missing, len(phases), done, failed, missing, clock(elapsed))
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
			icon := map[Phase]string{Done: "✓", Failed: "✗", NotFound: "?"}[r.phase]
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
