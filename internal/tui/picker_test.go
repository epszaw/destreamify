package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestPicker(t *testing.T) {
	var m tea.Model = NewPicker([]Playlist{{"Liked Songs", 120}, {"CC Focus", 4}, {"CC Rock", 4}})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	v := ansi.Strip(m.View())
	lines := strings.Split(v, "\n")
	if len(lines) != 12 {
		t.Fatalf("got %d lines, want 12:\n%s", len(lines), v)
	}
	if !strings.HasPrefix(lines[2], "> [x] Liked Songs") || !strings.Contains(lines[2], "120 tracks") ||
		!strings.Contains(lines[3], "  4 tracks") {
		t.Errorf("rows:\n%s", v)
	}
	if !strings.Contains(v, "Selected: 3/3 playlists, 128 tracks") || !strings.Contains(v, "↑/↓ - move · ⇧↑/↓ - extend · space - pick · A - all · enter - start · q - quit") {
		t.Errorf("footer:\n%s", v)
	}

	m, _ = m.Update(key(' ')) // unselect Liked Songs
	m, _ = m.Update(key('j')) // CC Focus
	m, _ = m.Update(key('j')) // CC Rock
	m, _ = m.Update(key('j')) // stays on the last one
	m, _ = m.Update(key(' ')) // unselect CC Rock
	m, _ = m.Update(key('k')) // CC Focus
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	v = ansi.Strip(m.View())
	if !strings.Contains(v, "[ ] Liked Songs") || !strings.Contains(v, "> [x] CC Focus") || !strings.Contains(v, "[ ] CC Rock") ||
		!strings.Contains(v, "Selected: 1/3 playlists, 4 tracks") {
		t.Errorf("after toggles:\n%s", v)
	}

	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter should start")
	}
	sel, ok := m.(Picker).Selected()
	if !ok || fmt.Sprint(sel) != "[false true false]" {
		t.Errorf("selected %v ok %v", sel, ok)
	}
}

func TestPickerNothingSelected(t *testing.T) {
	var m tea.Model = NewPicker([]Playlist{{"A", 1}, {"B", 2}})
	m, _ = m.Update(key(' '))
	m, _ = m.Update(key('j'))
	m, _ = m.Update(key(' '))
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("enter with nothing selected should not start")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "select at least one playlist") {
		t.Errorf("no hint:\n%s", v)
	}
	if _, cmd = m.Update(key('q')); cmd == nil {
		t.Fatal("q should quit")
	}
	if _, ok := m.(Picker).Selected(); ok {
		t.Error("quit is not a start")
	}
}

func TestPickerScroll(t *testing.T) {
	var items []Playlist
	for i := range 20 {
		items = append(items, Playlist{fmt.Sprintf("Playlist %02d", i), i})
	}
	var m tea.Model = NewPicker(items)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 10}) // 5 rows fit
	for range 7 {
		m, _ = m.Update(key('j'))
	}
	v := ansi.Strip(m.View())
	if !strings.Contains(v, "> [x] Playlist 07") || strings.Contains(v, "Playlist 02") || !strings.Contains(v, "rows 4–8 of 20") {
		t.Errorf("scroll:\n%s", v)
	}
	if n := len(strings.Split(v, "\n")); n != 10 {
		t.Errorf("got %d lines", n)
	}
}

// TestPickerEmojiWidth: lines with emoji fit the screen however the terminal
// measures them ("❤️" one or two cells, a flag two or four). A line one cell
// too wide wrapped and left stale lines on screen.
func TestPickerEmojiWidth(t *testing.T) {
	names := []string{"❤️", "Sad 😟", "🇪🇸 Canciones Españolas", "🇪🇸🇫🇷🇩🇪🇮🇹 Europe", "👨‍👩‍👧 Family", "☕ Calm", "🏭 Factorio OST", "Мои треки Shazam"}
	items := make([]Playlist, len(names))
	for i, n := range names {
		items[i] = Playlist{Name: n, Tracks: 120}
	}
	for _, w := range []int{30, 60, 80} {
		var m tea.Model = NewPicker(items)
		m, _ = m.Update(tea.WindowSizeMsg{Width: w, Height: 20})
		for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
			if got := textWidth(l); got >= w {
				t.Errorf("width %d: line is up to %d cells: %q", w, got, l)
			}
		}
	}
}

func TestPickerAll(t *testing.T) {
	var m tea.Model = NewPicker([]Playlist{{"A", 1}, {"B", 2}, {"C", 3}})
	sel := func() []bool { s, _ := m.(Picker).Selected(); return s }
	count := func() int { return m.(Picker).count() }
	m, _ = m.Update(key('A')) // all selected at first: clear all
	if count() != 0 {
		t.Fatalf("A with all selected: %v", sel())
	}
	m, _ = m.Update(key('A'))
	if count() != 3 {
		t.Fatalf("A with none selected: %v", sel())
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}) // unselect A
	before := m
	m, _ = m.Update(key('A')) // one unselected: select all
	if count() != 3 {
		t.Errorf("A with one unselected: %v", sel())
	}
	if before.(Picker).count() != 2 {
		t.Error("A changed an earlier model")
	}
}

func TestPickerExtend(t *testing.T) {
	var m tea.Model = NewPicker([]Playlist{{"A", 1}, {"B", 2}, {"C", 3}, {"D", 4}})
	m, _ = m.Update(key('A')) // clear all
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftDown})
	m, _ = m.Update(key('J'))
	if s, _ := m.(Picker).Selected(); !s[0] || !s[1] || !s[2] || s[3] || m.(Picker).cursor != 2 {
		t.Errorf("shift+down, J: selected %v cursor %d", s, m.(Picker).cursor)
	}
	m, _ = m.Update(key('j'))
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftUp}) // D and C, C already selected
	if s, _ := m.(Picker).Selected(); !s[3] || m.(Picker).count() != 4 || m.(Picker).cursor != 2 {
		t.Errorf("shift+up: selected %v cursor %d", s, m.(Picker).cursor)
	}
}
