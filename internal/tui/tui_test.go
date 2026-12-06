package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestView(t *testing.T) {
	titles := []string{"Amenra - A Solitary Reign", "Heaven In Her Arms - 月虹と深潭", "Sunn O))) - Big Church [megszentségteleníthetetlenségeskedéseitekért]", "Swans - The Seer", "Earth - Old Black"}
	var m tea.Model = New(titles, nil).WithLogFile("logs.txt", "logs.txt")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 70, Height: 6})
	for _, u := range []Update{
		{Row: 0, Phase: Done, Note: "flac"},
		{Row: 1, Phase: Downloading, Bar: true, Done: 12 << 20, Size: 40 << 20},
		{Row: 2, Phase: Failed, Note: "all candidates failed"},
		{Row: 3, Phase: Downloading, Bar: true, Done: 1 << 20, Size: 390 << 20},
		{Row: 4, Phase: Searching, Note: "searching"},
	} {
		m, _ = m.Update(u)
	}
	view := m.View()
	t.Log("\n" + view)
	lines := strings.Split(view, "\n")
	if len(lines) != 6 { // 3 visible rows + 3 footer lines
		t.Fatalf("got %d lines", len(lines))
	}
	for _, l := range lines {
		if w := ansi.StringWidth(ansi.Strip(l)); w > 69 {
			t.Errorf("line too wide (%d): %q", w, ansi.Strip(l))
		}
	}
	// Notes and bars start at the same column.
	col := func(line, sub string) int {
		i := strings.Index(line, sub)
		if i < 0 {
			t.Fatalf("%q not in %q", sub, line)
		}
		return ansi.StringWidth(line[:i])
	}
	plain := strings.Split(ansi.Strip(view), "\n")
	if a, b, c := col(plain[0], "flac"), col(plain[1], "█"), col(plain[2], "all candidates"); a != b || b != c {
		t.Errorf("right column misaligned: %d %d %d", a, b, c)
	}
	if !strings.Contains(view, "Total: 2/5, Downloaded: 1, Failed: 1, Review: 0, Not found: 0") {
		t.Errorf("footer wrong:\n%s", view)
	}
	// Bars of different sizes end at the same column.
	for range 4 { // select down to row 4, which scrolls by one
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc}) // unselect, keep the scroll
	v := strings.Split(ansi.Strip(m.View()), "\n")
	if ansi.StringWidth(v[0]) != ansi.StringWidth(v[2]) {
		t.Errorf("bars differ:\n%s\n%s", v[0], v[2])
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // page down, clamped
	if v := ansi.Strip(m.View()); !strings.HasPrefix(v, "3.") || !strings.Contains(v, "q - stop · rows 3–5 of 5 · ? - help") {
		t.Errorf("scroll wrong:\n%s", v)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}}) // page up
	if v := ansi.Strip(m.View()); !strings.HasPrefix(v, "1.") {
		t.Errorf("scroll wrong:\n%s", v)
	}
	if got := clock(2*time.Minute + 42*time.Second); got != "02:42" {
		t.Errorf("clock = %s", got)
	}
}

func TestReport(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four"}, nil)
	m, _ = m.Update(Update{Row: 0, Phase: Done})
	m, _ = m.Update(Update{Row: 1, Phase: Failed, Note: "all candidates failed"})
	m, _ = m.Update(Update{Row: 2, Phase: NotFound, Note: "not found"})
	m, _ = m.Update(Update{Row: 3, Phase: Review, Note: "uncertain match 0.70 (--include-review)"})
	m, _ = m.Update(Finished{})
	var b strings.Builder
	m.(Model).Report(&b)
	want := "Failed:\n  2. B - Two  (all candidates failed)\n" +
		"Review (download with --include-review):\n  4. D - Four  (uncertain match 0.70 (--include-review))\n" +
		"Not found:\n  3. C - Three  (not found)\n" +
		"Total: 4/4, Downloaded: 1, Failed: 1, Review: 1, Not found: 1"
	if !strings.HasPrefix(b.String(), want) {
		t.Errorf("got:\n%s", b.String())
	}
}

// hint returns how the help window lists key k: "" when it is not listed,
// else its description, with "off: " in front when it does nothing now.
// The lines under enter have no key and are found by their text.
func hint(m tea.Model, k string) string {
	for _, g := range m.(Model).helpGroups() {
		for _, h := range g.keys {
			if h.keys != k && (h.keys != "" || h.desc != k) {
				continue
			}
			if !h.on {
				return "off: " + h.desc
			}
			return h.desc
		}
	}
	return ""
}

func key(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

var enterKey = tea.KeyMsg{Type: tea.KeyEnter}

// runCmd runs cmd and the commands of a batch, returning their messages.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var msgs []tea.Msg
		for _, c := range b {
			msgs = append(msgs, runCmd(c)...)
		}
		return msgs
	}
	return []tea.Msg{msg}
}

func TestFilter(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four", "E - Five", "F - Six"}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 20})
	for _, u := range []Update{
		{Row: 0, Phase: Done}, {Row: 1, Phase: Searching}, {Row: 2, Phase: Downloading},
		{Row: 3, Phase: Failed}, {Row: 4, Phase: NotFound}, {Row: 5, Phase: Review},
	} {
		m, _ = m.Update(u)
	}
	want := map[string][]string{
		"active": {"B - Two", "C - Three"},
		"done":   {"A - One"},
		"review": {"D - Four", "E - Five", "F - Six"},
	}
	for _, name := range []string{"active", "done", "review"} {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
		if f := m.(Model).filter.String(); f != name {
			t.Fatalf("tab: got %s, want %s", f, name)
		}
		v := ansi.Strip(m.View())
		rows := strings.Split(v, "\n")
		for i, title := range want[name] {
			if !strings.Contains(rows[i], title) {
				t.Errorf("filter %s, row %d: want %s\n%s", name, i, title, v)
			}
		}
		if next := rows[len(want[name])]; strings.Contains(next, " - ") && !strings.HasPrefix(next, "─") {
			t.Errorf("filter %s shows extra rows:\n%s", name, v)
		}
		if !strings.Contains(rows[len(rows)-1], "filter: "+name) {
			t.Errorf("status line misses the filter:\n%s", v)
		}
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab}) // back to all
	if v := ansi.Strip(m.View()); !strings.HasPrefix(v, "1.") || !strings.Contains(v, "5. ?") {
		t.Errorf("all:\n%s", v)
	}
	// shift+tab goes backwards: all → review → done
	for _, name := range []string{"review", "done"} {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		if f := m.(Model).filter.String(); f != name {
			t.Errorf("shift+tab: got %s, want %s", f, name)
		}
	}
	// Tracks not started yet count as active.
	if !ShowActive.match(Waiting) || ShowActive.match(Review) {
		t.Error("active must hold unfinished tracks only")
	}
}

func TestRetry(t *testing.T) {
	got := make(chan []int, 1)
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four"}, nil).
		WithRetry(func(rows []int) { got <- rows })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 200, Height: 10})
	for _, u := range []Update{
		{Row: 0, Phase: Done}, {Row: 1, Phase: Failed, Note: "all candidates failed"},
		{Row: 2, Phase: NotFound, Note: "not found"}, {Row: 3, Phase: Review},
	} {
		m, _ = m.Update(u)
	}
	m, _ = m.Update(Finished{})
	if v := ansi.Strip(m.View()); !strings.Contains(v, "finished · q - quit · ? - help") {
		t.Errorf("status line:\n%s", v)
	}
	if h := hint(m, "enter"); h != "act on all tracks:" {
		t.Errorf("enter hint: %q", h)
	}
	m, cmd := m.Update(enterKey)
	if cmd == nil {
		t.Fatal("enter should return a command")
	}
	runCmd(cmd)
	if rows := <-got; len(rows) != 2 || rows[0] != 1 || rows[1] != 2 {
		t.Errorf("retried rows %v", rows)
	}
	mm := m.(Model)
	if mm.rows[1].phase != Waiting || mm.rows[2].note != "retry queued" || !mm.end.IsZero() {
		t.Errorf("rows not queued / still finished: %+v", mm.rows)
	}
	v := ansi.Strip(m.View())
	if !strings.Contains(v, "q - stop") || !strings.HasPrefix(hint(m, "enter"), "off: ") {
		t.Errorf("status line after retry:\n%s\nenter: %q", v, hint(m, "enter"))
	}
	if _, cmd := m.Update(enterKey); cmd != nil {
		t.Error("nothing left to retry: enter should do nothing")
	}
	if _, cmd := m.Update(key('r')); cmd != nil {
		t.Error("r is no longer a key")
	}
}

func TestStaysOpenAfterFinish(t *testing.T) {
	var m tea.Model = New([]string{"A - One"}, nil)
	m, _ = m.Update(Update{Row: 0, Phase: Done})
	m, cmd := m.Update(Finished{})
	if cmd != nil {
		t.Fatal("TUI should stay open after finishing")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "finished · q - quit") {
		t.Errorf("status:\n%s", v)
	}
	if _, cmd = m.Update(key('q')); cmd == nil {
		t.Error("q should quit after finishing")
	}
	// After the user pressed q to stop, Finished closes the TUI.
	var s tea.Model = New([]string{"A - One"}, nil)
	s, _ = s.Update(key('q'))
	if _, cmd = s.Update(Finished{}); cmd == nil {
		t.Error("should quit when the user stopped the run")
	}
}

func TestOpen(t *testing.T) {
	var opened []string
	openPath = func(p string) error { opened = append(opened, p); return nil }
	out := filepath.Join(t.TempDir(), "downloads")
	var m tea.Model = New([]string{"A - One"}, nil).WithOutputDir(out).WithLogFile("/x/logs.txt", "~/logs.txt")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 300, Height: 10})
	if h, l := hint(m, "o"), hint(m, "l"); h != "open "+out || l != "open the log ~/logs.txt" {
		t.Errorf("hints: o %q, l %q", h, l)
	}
	for _, k := range []rune{'o', 'l'} {
		_, cmd := m.Update(key(k))
		if cmd == nil {
			t.Fatalf("%c should return a command", k)
		}
		m, _ = m.Update(cmd())
	}
	if len(opened) != 2 || opened[0] != out || opened[1] != "/x/logs.txt" {
		t.Errorf("opened %q", opened)
	}
	if _, err := os.Stat(out); err != nil {
		t.Errorf("output dir not created: %v", err)
	}
	m, _ = m.Update(openedMsg{path: "/x/logs.txt", err: errors.New("no app")})
	if v := ansi.Strip(m.View()); !strings.Contains(v, "cannot open /x/logs.txt: no app") {
		t.Errorf("error not shown:\n%s", v)
	}
}

func TestFooterAtBottom(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two"}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	if len(lines) != 12 {
		t.Fatalf("got %d lines, want 12:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if !strings.HasPrefix(lines[1], "2.") || lines[2] != "" || lines[8] != "" || !strings.HasPrefix(lines[9], "─") {
		t.Errorf("footer not pinned:\n%s", strings.Join(lines, "\n"))
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab}) // empty filter: one "no tracks" line
	if lines := strings.Split(m.View(), "\n"); len(lines) != 12 {
		t.Errorf("empty filter: got %d lines", len(lines))
	}
}

func TestIncludeReview(t *testing.T) {
	got := make(chan []int, 1)
	retried := make(chan []int, 1)
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three"}, nil).
		WithIncludeReview(func(rows []int) { got <- rows }).
		WithRetry(func(rows []int) { retried <- rows })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 200, Height: 10})
	for _, u := range []Update{
		{Row: 0, Phase: Done}, {Row: 1, Phase: Review, Note: "uncertain match 0.70 (--include-review)"}, {Row: 2, Phase: NotFound},
	} {
		m, _ = m.Update(u)
	}
	m, _ = m.Update(Finished{})
	if h := hint(m, "  uncertain match → download"); h == "" || strings.HasPrefix(h, "off: ") {
		t.Errorf("include hint: %q", h)
	}
	// Without a selection enter downloads the uncertain match and retries the
	// not found track, each by its state.
	m, cmd := m.Update(enterKey)
	runCmd(cmd)
	if rows := <-got; len(rows) != 1 || rows[0] != 1 {
		t.Errorf("included rows %v", rows)
	}
	if rows := <-retried; len(rows) != 1 || rows[0] != 2 {
		t.Errorf("retried rows %v", rows)
	}
	mm := m.(Model)
	if mm.rows[1].phase != Waiting || mm.rows[1].note != "download queued" || mm.rows[2].note != "retry queued" || !mm.end.IsZero() {
		t.Errorf("after enter: %+v", mm.rows)
	}
	if _, cmd := m.Update(enterKey); cmd != nil {
		t.Error("nothing to include: enter should do nothing")
	}
}

func TestConfirmQuit(t *testing.T) {
	cancelled := 0
	var m tea.Model = New([]string{"A - One", "B - Two"}, func() { cancelled++ })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 10})
	m, _ = m.Update(Update{Row: 0, Phase: Downloading, Bar: true, Done: 1, Size: 10})

	m, cmd := m.Update(key('q'))
	if cmd != nil || cancelled != 0 {
		t.Fatal("q while downloading should ask first")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "1 download(s) in progress — stop? y - yes · n/esc - no") {
		t.Errorf("no prompt:\n%s", v)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab}) // other keys are ignored while asking
	if m.(Model).filter != ShowAll {
		t.Error("f should be ignored during the prompt")
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if v := ansi.Strip(m.View()); strings.Contains(v, "in progress —") || cancelled != 0 {
		t.Errorf("esc should cancel the prompt:\n%s", v)
	}
	m, _ = m.Update(key('q'))
	m, _ = m.Update(key('n'))
	if m.(Model).stopping || cancelled != 0 {
		t.Error("n should cancel")
	}
	m, _ = m.Update(key('q'))
	m, _ = m.Update(key('y'))
	if !m.(Model).stopping || cancelled != 1 {
		t.Error("y should stop the run")
	}
	// still downloading while stopping: q asks again, y quits
	m, _ = m.Update(key('q'))
	if v := ansi.Strip(m.View()); !strings.Contains(v, "quit now? y - yes") {
		t.Errorf("no second prompt:\n%s", v)
	}
	if _, cmd = m.Update(key('y')); cmd == nil {
		t.Error("y should quit")
	}

	// nothing downloading: q stops at once; ctrl+c never asks
	var idle tea.Model = New([]string{"A - One"}, nil)
	idle, _ = idle.Update(key('q'))
	if !idle.(Model).stopping {
		t.Error("q without downloads should stop at once")
	}
	var busy tea.Model = New([]string{"A - One"}, nil)
	busy, _ = busy.Update(Update{Row: 0, Phase: Downloading})
	busy, _ = busy.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !busy.(Model).stopping {
		t.Error("ctrl+c should stop without asking")
	}
}

func TestSkip(t *testing.T) {
	calls := 0
	var m tea.Model = New([]string{"A - One", "B - Two"}, nil).WithSkip(func([]int) int { calls++; return 1 })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 200, Height: 10})
	m, _ = m.Update(Update{Row: 1, Phase: Downloading, Note: "requesting from x"})
	m, _ = m.Update(Update{Row: 0, Phase: Downloading, Queued: true, Note: "queued at peer (1/3) · next peer in 9:59"})
	// Peer queues are left only for chosen tracks, not for all.
	if h := hint(m, "  queued at a peer → try other peers"); h != "" {
		t.Errorf("skip hint without a selection: %q", h)
	}
	if _, cmd := m.Update(enterKey); cmd != nil {
		t.Error("enter without a selection should not skip peer queues")
	}
	m, _ = m.Update(key('j')) // A, queued
	if h := hint(m, "  queued at a peer → try other peers"); h == "" || strings.HasPrefix(h, "off: ") {
		t.Errorf("skip hint: %q", h)
	}
	_, cmd := m.Update(enterKey)
	if cmd == nil {
		t.Fatal("enter should return a command")
	}
	m, _ = m.Update(cmd())
	if v := ansi.Strip(m.View()); calls != 1 || !strings.Contains(v, "skipped 1 queued download, trying the next peer") {
		t.Errorf("after enter (calls %d):\n%s", calls, v)
	}
	m, _ = m.Update(skippedMsg{0})
	if v := ansi.Strip(m.View()); !strings.Contains(v, "nothing is queued at a peer") {
		t.Errorf("zero skipped:\n%s", v)
	}
}

func typeText(m tea.Model, s string) tea.Model {
	for _, r := range s {
		if r == ' ' {
			m, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		} else {
			m, _ = m.Update(key(r))
		}
	}
	return m
}

func TestSearch(t *testing.T) {
	var m tea.Model = New([]string{
		"Kevin MacLeod - Monkeys Spinning Monkeys", "Kevin MacLeod - Sneaky Snitch",
		"Nine Inch Nails - Discipline", "Jonathan Coulton - Code Monkey",
	}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 20})
	m, _ = m.Update(Update{Row: 3, Phase: Failed})
	shown := func() []int { return m.(Model).visible() }

	m, _ = m.Update(key('/'))
	m = typeText(m, "monkey KEVIN") // every word, any order and case
	if got := shown(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("visible %v", got)
	}
	v := ansi.Strip(m.View())
	if !strings.Contains(v, "/monkey KEVIN█ type to search · enter - keep · esc - clear") {
		t.Errorf("prompt:\n%s", v)
	}
	if !strings.HasPrefix(v, "1. ") {
		t.Errorf("rows keep their numbers:\n%s", v)
	}
	// Keys go to the query while typing: q does not quit.
	m, cmd := m.Update(key('q'))
	if cmd != nil || m.(Model).query != "monkey KEVINq" || m.(Model).filter != ShowAll {
		t.Errorf("q while typing: query %q", m.(Model).query)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlW})
	if q := m.(Model).query; q != "monkey " {
		t.Errorf("after backspace and ctrl+w: %q", q)
	}
	if got := shown(); len(got) != 2 || got[1] != 3 {
		t.Errorf("monkey: visible %v", got)
	}

	// enter keeps the filter, and the keys work again.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if mm := m.(Model); mm.editing || mm.query != "monkey" {
		t.Errorf("enter: editing %v, query %q", mm.editing, mm.query)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, `q - stop · search: "monkey" · esc - clear`) {
		t.Errorf("kept filter:\n%s", v)
	}
	// The search combines with the status filter.
	for range ShowReview {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	}
	if got := shown(); len(got) != 1 || got[0] != 3 {
		t.Errorf("monkey + review: visible %v", got)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if v := ansi.Strip(m.View()); !strings.Contains(v, `no tracks match "monkey", filter: done (esc - clear search)`) {
		t.Errorf("empty result:\n%s", v)
	}

	// esc clears the search instead of quitting.
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil || m.(Model).query != "" || m.(Model).stopping {
		t.Errorf("esc should clear the search, not stop")
	}
	if v := ansi.Strip(m.View()); strings.Contains(v, "search:") || !strings.Contains(v, "filter: done") {
		t.Errorf("search still shown:\n%s", v)
	}

	// esc while typing drops the query.
	m, _ = m.Update(key('/'))
	m = typeText(m, "nails")
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if mm := m.(Model); mm.editing || mm.query != "" {
		t.Errorf("esc while typing: editing %v, query %q", mm.editing, mm.query)
	}
	// Then esc stops as before.
	if m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc}); !m.(Model).stopping {
		t.Error("esc without a search should stop")
	}
}

func TestSelect(t *testing.T) {
	retried, included, skipped := make(chan []int, 1), make(chan []int, 1), make(chan []int, 1)
	var m tea.Model = New([]string{
		"A - One", "B - Two", "C - Three", "D - Four", "E - Five", "F - Six",
	}, nil).
		WithRetry(func(rows []int) { retried <- rows }).
		WithIncludeReview(func(rows []int) { included <- rows }).
		WithSkip(func(rows []int) int { skipped <- rows; return len(rows) })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 6}) // 3 rows on screen
	for _, u := range []Update{
		{Row: 0, Phase: Failed}, {Row: 1, Phase: Done}, {Row: 2, Phase: Review},
		{Row: 3, Phase: Downloading, Queued: true}, {Row: 4, Phase: Failed}, {Row: 5, Phase: NotFound},
	} {
		m, _ = m.Update(u)
	}
	sel := func() int { return m.(Model).sel }
	run := func(cmd tea.Cmd) { runCmd(cmd) }

	m, _ = m.Update(key('j')) // first move selects the top row on screen
	if sel() != 0 {
		t.Fatalf("j: sel %d", sel())
	}
	v := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.Contains(v[len(v)-1], "track 1 selected · esc - clear") {
		t.Errorf("status line for a failed row:\n%s", v[len(v)-1])
	}
	if e, r, s := hint(m, "enter"), hint(m, "  failed / not found → search again"), hint(m, "  queued at a peer → try other peers"); e != "act on each track by its state:" ||
		strings.HasPrefix(r, "off: ") || !strings.HasPrefix(s, "off: ") {
		t.Errorf("hints for a failed row: enter %q, retry %q, skip %q", e, r, s)
	}
	// enter on a failed row retries only that row.
	m, cmd := m.Update(enterKey)
	run(cmd)
	if rows := <-retried; len(rows) != 1 || rows[0] != 0 {
		t.Errorf("enter on failed: %v", rows)
	}
	if m.(Model).rows[4].phase != Failed {
		t.Error("enter touched an unselected row")
	}

	// j moves down and scrolls; k moves up.
	m, _ = m.Update(key('j'))
	m, _ = m.Update(key('j'))
	m, _ = m.Update(key('j'))
	if sel() != 3 || m.(Model).offset != 1 {
		t.Errorf("jjj: sel %d offset %d", sel(), m.(Model).offset)
	}
	// enter on a row queued at a peer skips only that row.
	m, cmd = m.Update(enterKey)
	run(cmd)
	if rows := <-skipped; len(rows) != 1 || rows[0] != 3 {
		t.Errorf("enter on queued: %v", rows)
	}
	m, _ = m.Update(key('k'))
	if sel() != 2 {
		t.Errorf("k: sel %d", sel())
	}
	// enter on an uncertain match downloads only that row.
	m, cmd = m.Update(enterKey)
	run(cmd)
	if rows := <-included; len(rows) != 1 || rows[0] != 2 {
		t.Errorf("enter on review: %v", rows)
	}
	// enter on a done row says so and does nothing.
	m, _ = m.Update(key('k')) // B - Two, done
	if m, cmd = m.Update(enterKey); cmd == nil || !strings.Contains(m.(Model).flash, "nothing to do for the selected track") {
		t.Errorf("enter on a done row: flash %q", m.(Model).flash)
	}
	select {
	case rows := <-retried:
		t.Errorf("enter on a done row retried %v", rows)
	default:
	}

	// G and g go to the ends, with the selection.
	m, _ = m.Update(key('G'))
	if sel() != 5 || m.(Model).offset != 3 {
		t.Errorf("G: sel %d offset %d", sel(), m.(Model).offset)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "6. ? F - Six") {
		t.Errorf("selected row missing:\n%s", v)
	}
	m, _ = m.Update(key('g'))
	if sel() != 0 || m.(Model).offset != 0 {
		t.Errorf("g: sel %d offset %d", sel(), m.(Model).offset)
	}

	// Navigation follows the search: only rows with an "e".
	m, _ = m.Update(key('/'))
	m = typeText(m, "e") // One, Three, Five
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if sel() != 0 {
		t.Errorf("selection lost after search: %d", sel())
	}
	m, _ = m.Update(key('j'))
	if sel() != 2 {
		t.Errorf("j in search: sel %d, want 2 (C - Three)", sel())
	}
	m, _ = m.Update(key('G'))
	if sel() != 4 {
		t.Errorf("G in search: sel %d, want 4 (E - Five)", sel())
	}

	// esc: first the selection, then the search, then stop.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if sel() != -1 || m.(Model).query != "e" {
		t.Errorf("first esc: sel %d query %q", sel(), m.(Model).query)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.(Model).query != "" || m.(Model).stopping {
		t.Errorf("second esc: query %q stopping %v", m.(Model).query, m.(Model).stopping)
	}
	// Without a selection, enter retries every failed row again but leaves
	// the peer queues alone.
	m, cmd = m.Update(enterKey)
	run(cmd)
	if rows := <-retried; len(rows) != 2 || rows[0] != 4 || rows[1] != 5 {
		t.Errorf("enter without selection: %v", rows)
	}
	select {
	case rows := <-skipped:
		t.Errorf("enter without selection skipped %v", rows)
	default:
	}

	// A selected row that leaves the status filter is unselected.
	m, _ = m.Update(Update{Row: 0, Phase: Failed})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab}) // review
	m, _ = m.Update(key('j'))
	if sel() != 0 {
		t.Fatalf("select in review: %d", sel())
	}
	m, _ = m.Update(Update{Row: 0, Phase: Searching})
	if sel() != -1 {
		t.Errorf("row left the filter, still selected: %d", sel())
	}
}

func TestHelp(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two"}, nil).
		WithRetry(func([]int) {}).WithLogFile("/x/logs.txt", "~/logs.txt")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	m, _ = m.Update(Update{Row: 1, Phase: Failed})
	if v := ansi.Strip(m.View()); !strings.HasSuffix(v, "q - stop · ? - help") {
		t.Errorf("footer:\n%s", v)
	}
	m, _ = m.Update(key('?'))
	v := ansi.Strip(m.View())
	t.Log("\n" + v)
	lines := strings.Split(v, "\n")
	if len(lines) != 30 {
		t.Errorf("got %d lines, want the screen height", len(lines))
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > 59 {
			t.Errorf("line too wide (%d): %q", w, l)
		}
	}
	for _, want := range []string{"Keys", "j/k", "select a track", "tab/⇧tab", "^u/^d", "enter", "act on all tracks:", "failed / not found → search again", "open the log ~/logs.txt", "? or esc - close"} {
		if !strings.Contains(v, want) {
			t.Errorf("help misses %q", want)
		}
	}
	if strings.Contains(v, "uncertain") || strings.Contains(v, "peer") {
		t.Error("help lists keys of features that are not set up")
	}
	// Keys do nothing while the help is open, except closing it.
	m, cmd := m.Update(enterKey)
	if cmd != nil || m.(Model).rows[1].phase != Failed {
		t.Error("enter acted behind the help window")
	}
	m, cmd = m.Update(key('q'))
	if cmd != nil || m.(Model).help || m.(Model).stopping {
		t.Error("q should close the help, not stop")
	}
	m, _ = m.Update(key('?'))
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.(Model).help {
		t.Error("esc should close the help")
	}
	// A small terminal shows the top of the box.
	m, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 8})
	m, _ = m.Update(key('?'))
	if lines := strings.Split(ansi.Strip(m.View()), "\n"); len(lines) != 8 || !strings.Contains(lines[1], "Keys") {
		t.Errorf("small help:\n%s", strings.Join(lines, "\n"))
	}
	// While typing a search, ? is part of the query.
	m, _ = m.Update(key('?'))
	m, _ = m.Update(key('/'))
	m, _ = m.Update(key('?'))
	if mm := m.(Model); mm.help || mm.query != "?" {
		t.Errorf("? while typing: help %v, query %q", mm.help, mm.query)
	}
}

func TestMark(t *testing.T) {
	retried := make(chan []int, 1)
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four"}, nil).
		WithRetry(func(rows []int) { retried <- rows })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 10})
	for _, u := range []Update{{Row: 0, Phase: Failed}, {Row: 1, Phase: Done}, {Row: 2, Phase: NotFound}, {Row: 3, Phase: Failed}} {
		m, _ = m.Update(u)
	}
	space := tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	before := m
	m, _ = m.Update(space) // no selection: selects the top row and marks it
	m, _ = m.Update(key('j'))
	m, _ = m.Update(space) // B: done, marked anyway
	m, _ = m.Update(key('j'))
	m, _ = m.Update(space)
	m, _ = m.Update(space) // C: marked and unmarked again
	if got := m.(Model).markedRows(); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("marked %v", got)
	}
	if len(before.(Model).markedRows()) != 0 {
		t.Error("marking changed an earlier model")
	}
	v := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.Contains(v[len(v)-1], "2 marked + track 3 · esc - clear") {
		t.Errorf("status line: %s", v[len(v)-1])
	}
	if h := hint(m, "enter"); h != "act on each track by its state:" {
		t.Errorf("enter hint: %q", h)
	}
	// enter acts on the marked rows and the one under the cursor (C, not
	// found), not on the others (D).
	m, cmd := m.Update(enterKey)
	runCmd(cmd)
	if rows := <-retried; len(rows) != 2 || rows[0] != 0 || rows[1] != 2 {
		t.Errorf("enter on marked rows and the cursor: %v", rows)
	}
	// esc drops the marks and the selection together.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if mm := m.(Model); len(mm.markedRows()) != 0 || mm.sel != -1 || mm.stopping {
		t.Errorf("esc: marked %v sel %d", mm.markedRows(), mm.sel)
	}
	// Space no longer pages.
	if m, _ = m.Update(space); m.(Model).offset != 0 {
		t.Error("space scrolled")
	}
}

func TestPauseKeys(t *testing.T) {
	paused, resumed := make(chan []int, 1), make(chan []int, 1)
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four"}, nil).
		WithPause(func(rows []int) { paused <- rows }, func(rows []int) { resumed <- rows })
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 10})
	for _, u := range []Update{{Row: 0, Phase: Downloading}, {Row: 1, Phase: Done}, {Row: 2, Phase: Waiting}, {Row: 3, Phase: Searching}} {
		m, _ = m.Update(u)
	}
	// enter does not pause.
	if _, cmd := m.Update(enterKey); cmd != nil {
		t.Error("enter should not pause")
	}
	if h := hint(m, "P"); h != "pause all waiting and running tracks" {
		t.Errorf("P hint: %q", h)
	}
	// With a selection P pauses only the chosen rows.
	m, _ = m.Update(key('j'))
	m, _ = m.Update(key('j')) // B, done
	if m, cmd := m.Update(key('P')); cmd == nil || !strings.Contains(m.(Model).flash, "no selected track is waiting or running") {
		t.Errorf("P on a done row: %q", m.(Model).flash)
	}
	m, _ = m.Update(key('j')) // C, waiting
	m, cmd := m.Update(key('P'))
	runCmd(cmd)
	if rows := <-paused; len(rows) != 1 || rows[0] != 2 {
		t.Errorf("P on the selected row: %v", rows)
	}
	// Without a selection P pauses every waiting or running row.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m, cmd = m.Update(key('P'))
	runCmd(cmd)
	if rows := <-paused; len(rows) != 3 || rows[0] != 0 || rows[1] != 2 || rows[2] != 3 {
		t.Errorf("P: %v", rows)
	}
	if m.(Model).rows[0].note != "pausing…" {
		t.Errorf("running row note %q", m.(Model).rows[0].note)
	}
	for _, i := range []int{0, 2, 3} {
		m, _ = m.Update(Update{Row: i, Phase: Paused, Note: "paused"})
	}
	m, _ = m.Update(Finished{}) // nothing left running
	v := ansi.Strip(m.View())
	if !strings.Contains(v, "paused · q - quit") || !strings.Contains(v, "3 paused") || !strings.Contains(v, "Paused: 3") || !strings.Contains(v, "‖ A - One") {
		t.Errorf("all paused:\n%s", v)
	}
	if m.(Model).rows[0].phase != Paused {
		t.Error("Finished must keep paused rows")
	}
	// enter on the selected paused row resumes only that row.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = m.Update(key('j')) // A
	m, cmd = m.Update(enterKey)
	runCmd(cmd)
	if rows := <-resumed; len(rows) != 1 || rows[0] != 0 {
		t.Errorf("resume: %v", rows)
	}
	if mm := m.(Model); mm.rows[0].phase != Waiting || mm.rows[0].note != "resume queued" || !mm.end.IsZero() {
		t.Errorf("after resume: phase %v, end %v", mm.rows[0].phase, mm.end)
	}
	// Without a selection enter resumes nothing.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if _, cmd = m.Update(enterKey); cmd != nil {
		t.Error("enter without a selection should not resume")
	}
	if !ShowReview.match(Paused) || ShowActive.match(Paused) {
		t.Error("paused rows should show under review, not active")
	}
}

func TestMarkAll(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three"}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 10})
	m, _ = m.Update(Update{Row: 1, Phase: Done})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab}) // active: A and C
	before := m
	m, _ = m.Update(key('A'))
	if got := m.(Model).markedRows(); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("A marked %v, want the shown rows 0 and 2", got)
	}
	if len(before.(Model).markedRows()) != 0 {
		t.Error("A changed an earlier model")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "2 marked") {
		t.Errorf("status:\n%s", v)
	}
	m, _ = m.Update(key('A')) // all shown are marked: unmark them
	if got := m.(Model).markedRows(); len(got) != 0 {
		t.Errorf("second A left %v marked", got)
	}
}

func TestPageKeys(t *testing.T) {
	titles := make([]string, 20)
	for i := range titles {
		titles[i] = fmt.Sprintf("A - %d", i)
	}
	var m tea.Model = New(titles, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 8}) // 5 rows on screen
	for _, k := range []tea.KeyMsg{key(']'), {Type: tea.KeyCtrlD}, {Type: tea.KeyPgDown}} {
		before := m.(Model).offset
		m, _ = m.Update(k)
		if got := m.(Model).offset; got != before+5 {
			t.Errorf("%s: offset %d, want %d", k, got, before+5)
		}
	}
	for _, k := range []tea.KeyMsg{key('['), {Type: tea.KeyCtrlU}, {Type: tea.KeyPgUp}} {
		before := m.(Model).offset
		m, _ = m.Update(k)
		if got := m.(Model).offset; got != before-5 {
			t.Errorf("%s: offset %d, want %d", k, got, before-5)
		}
	}
}

func TestEmojiTitleWidth(t *testing.T) {
	var m tea.Model = New([]string{"A - ❤️", "B - ❤️❤️❤️ Sad 😟", "🇪🇸 - Canciones 🇪🇸🇪🇸🇪🇸🇪🇸🇪🇸🇪🇸🇪🇸🇪🇸🇪🇸"}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	m, _ = m.Update(Update{Row: 1, Phase: Done, Note: "mp3 320 ❤️"})
	m, _ = m.Update(key('j'))
	for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		if got := textWidth(l); got >= 40 {
			t.Errorf("line is up to %d cells: %q", got, l)
		}
	}
}

func TestExtendMarks(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four", "E - Five"}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 12})
	before := m
	m, _ = m.Update(key('J')) // no selection: selects and marks the top row
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftDown})
	m, _ = m.Update(key('J'))
	if got := m.(Model).markedRows(); len(got) != 3 || got[2] != 2 || m.(Model).sel != 2 {
		t.Fatalf("J, shift+down, J: marked %v sel %d", got, m.(Model).sel)
	}
	if len(before.(Model).markedRows()) != 0 {
		t.Error("J changed an earlier model")
	}
	// Plain moves keep the marks; shift+up adds to them.
	m, _ = m.Update(key('j'))
	m, _ = m.Update(key('j')) // E
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftUp})
	if got := m.(Model).markedRows(); len(got) != 5 || m.(Model).sel != 3 {
		t.Errorf("shift+up: marked %v sel %d", got, m.(Model).sel)
	}
	if h := hint(m, "⇧↑/↓ J/K"); h != "mark tracks while moving up / down" {
		t.Errorf("hint: %q", h)
	}
}
