package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

func TestView(t *testing.T) {
	titles := []string{"Amenra - A Solitary Reign", "Heaven In Her Arms - 月虹と深潭", "Sunn O))) - Big Church [megszentségteleníthetetlenségeskedéseitekért]", "Swans - The Seer", "Earth - Old Black"}
	var m tea.Model = New(titles, nil, "log: logs.txt")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 70, Height: 7})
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
	if len(lines) != 7 { // 3 visible rows + 4 footer lines
		t.Fatalf("got %d lines", len(lines))
	}
	for _, l := range lines {
		if w := runewidth.StringWidth(ansi.Strip(l)); w > 69 {
			t.Errorf("line too wide (%d): %q", w, ansi.Strip(l))
		}
	}
	// Notes and bars start at the same column.
	col := func(line, sub string) int {
		i := strings.Index(line, sub)
		if i < 0 {
			t.Fatalf("%q not in %q", sub, line)
		}
		return runewidth.StringWidth(line[:i])
	}
	plain := strings.Split(ansi.Strip(view), "\n")
	if a, b, c := col(plain[0], "flac"), col(plain[1], "█"), col(plain[2], "all candidates"); a != b || b != c {
		t.Errorf("right column misaligned: %d %d %d", a, b, c)
	}
	if !strings.Contains(view, "Total: 2/5, Downloaded: 1, Failed: 1, Not found: 0") {
		t.Errorf("footer wrong:\n%s", view)
	}
	// Bars of different sizes end at the same column.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	v := strings.Split(ansi.Strip(m.View()), "\n")
	if runewidth.StringWidth(v[0]) != runewidth.StringWidth(v[2]) {
		t.Errorf("bars differ:\n%s\n%s", v[0], v[2])
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // page down, clamped
	if v := ansi.Strip(m.View()); !strings.HasPrefix(v, "3.") || !strings.Contains(v, "rows 3–5 of 5 · [ - PgUp, ] - PgDown") {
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
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three"}, nil, "")
	m, _ = m.Update(Update{Row: 0, Phase: Done})
	m, _ = m.Update(Update{Row: 1, Phase: Failed, Note: "all candidates failed"})
	m, _ = m.Update(Update{Row: 2, Phase: NotFound, Note: "not found"})
	m, _ = m.Update(Finished{})
	var b strings.Builder
	m.(Model).Report(&b)
	want := "Failed:\n  2. B - Two  (all candidates failed)\nNot found:\n  3. C - Three  (not found)\nTotal: 3/3, Downloaded: 1, Failed: 1, Not found: 1"
	if !strings.HasPrefix(b.String(), want) {
		t.Errorf("got:\n%s", b.String())
	}
}

func key(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

func TestFilter(t *testing.T) {
	var m tea.Model = New([]string{"A - One", "B - Two", "C - Three", "D - Four", "E - Five"}, nil, "")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 20})
	for _, u := range []Update{
		{Row: 0, Phase: Done}, {Row: 1, Phase: Searching}, {Row: 2, Phase: Downloading},
		{Row: 3, Phase: Failed}, {Row: 4, Phase: NotFound},
	} {
		m, _ = m.Update(u)
	}
	want := map[string]string{"search": "B - Two", "in progress": "C - Three", "done": "A - One", "failed": "D - Four", "not found": "E - Five"}
	for _, name := range []string{"search", "in progress", "done", "failed", "not found"} {
		m, _ = m.Update(key('f'))
		v := ansi.Strip(m.View())
		rows := strings.Split(v, "\n")
		if !strings.Contains(rows[0], want[name]) || strings.Contains(rows[1], " - ") && !strings.HasPrefix(rows[1], "─") {
			t.Errorf("filter %s:\n%s", name, v)
		}
		if !strings.Contains(v, "f - show [all|search|in progress|done|failed|not found] only") {
			t.Errorf("keys line missing:\n%s", v)
		}
	}
	m, _ = m.Update(key('f')) // back to all
	if v := ansi.Strip(m.View()); !strings.HasPrefix(v, "1.") || !strings.Contains(v, "5. ?") {
		t.Errorf("all:\n%s", v)
	}
}

func TestStaysOpenAfterFinish(t *testing.T) {
	var m tea.Model = New([]string{"A - One"}, nil, "")
	m, _ = m.Update(Update{Row: 0, Phase: Done})
	m, cmd := m.Update(Finished{})
	if cmd != nil {
		t.Fatal("TUI should stay open after finishing")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "finished · q quit") {
		t.Errorf("status:\n%s", v)
	}
	if _, cmd = m.Update(key('q')); cmd == nil {
		t.Error("q should quit after finishing")
	}
	// After the user pressed q to stop, Finished closes the TUI.
	var s tea.Model = New([]string{"A - One"}, nil, "")
	s, _ = s.Update(key('q'))
	if _, cmd = s.Update(Finished{}); cmd == nil {
		t.Error("should quit when the user stopped the run")
	}
}

func TestOpenOutputDir(t *testing.T) {
	var opened string
	openDir = func(dir string) error { opened = dir; return nil }
	var m tea.Model = New([]string{"A - One"}, nil, "log: logs.txt").WithOutputDir("./downloads")
	if v := ansi.Strip(m.View()); !strings.Contains(v, "q stop · o - open ./downloads · log: logs.txt") {
		t.Errorf("status line:\n%s", v)
	}
	_, cmd := m.Update(key('o'))
	if cmd == nil {
		t.Fatal("o should return a command")
	}
	m, _ = m.Update(cmd())
	if opened != "./downloads" {
		t.Errorf("opened %q", opened)
	}
	m, _ = m.Update(openedMsg{err: errors.New("no file manager")})
	if v := ansi.Strip(m.View()); !strings.Contains(v, "cannot open ./downloads: no file manager") {
		t.Errorf("error not shown:\n%s", v)
	}
}
