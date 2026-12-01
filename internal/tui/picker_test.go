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
	if !strings.Contains(v, "Selected: 3/3 playlists, 128 tracks") || !strings.Contains(v, "↑/↓, j/k - move · space - select · enter - start · q - quit") {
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
