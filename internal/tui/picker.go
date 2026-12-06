package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Playlist is one entry of the playlist picker.
type Playlist struct {
	Name   string
	Tracks int
}

// Picker is the bubbletea model of the playlist selection shown before a run:
// every playlist starts selected, space toggles, enter starts.
type Picker struct {
	items         []Playlist
	selected      []bool
	cursor        int
	offset        int
	width, height int
	flash         string
	done          bool // enter pressed with a selection
}

// NewPicker lists the playlists, all selected.
func NewPicker(items []Playlist) Picker {
	sel := make([]bool, len(items))
	for i := range sel {
		sel[i] = true
	}
	return Picker{items: items, selected: sel, width: 80, height: 24}
}

// Selected reports which playlists are selected, in the order given to
// NewPicker. ok is false when the user quit instead of starting.
func (p Picker) Selected() (sel []bool, ok bool) {
	return append([]bool(nil), p.selected...), p.done
}

func (p Picker) Init() tea.Cmd { return nil }

const pickerHeader, pickerFooter = 2, 3 // title + blank; separator, summary, keys

func (p Picker) listHeight() int { return max(1, p.height-pickerHeader-pickerFooter) }

func (p Picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = msg.Width, msg.Height
	case tea.KeyMsg:
		p.flash = ""
		switch msg.String() {
		case "up", "k":
			p.cursor--
		case "down", "j":
			p.cursor++
		case "shift+up", "K":
			p.extend(-1)
		case "shift+down", "J":
			p.extend(1)
		case "home", "g":
			p.cursor = 0
		case "end", "G":
			p.cursor = len(p.items) - 1
		case "pgup", "[":
			p.cursor -= p.listHeight()
		case "pgdown", "]":
			p.cursor += p.listHeight()
		case " ":
			if len(p.items) > 0 {
				sel := append([]bool(nil), p.selected...)
				sel[p.cursor] = !sel[p.cursor]
				p.selected = sel
			}
		case "A":
			// Select all, or clear all when all are selected already.
			all := p.count() < len(p.items)
			sel := make([]bool, len(p.items)) // a copy: earlier models keep theirs
			for i := range sel {
				sel[i] = all
			}
			p.selected = sel
		case "enter":
			if p.count() == 0 {
				p.flash = "select at least one playlist"
				break
			}
			p.done = true
			return p, tea.Quit
		case "q", "esc", "ctrl+c":
			return p, tea.Quit
		}
	}
	p.cursor = max(0, min(p.cursor, len(p.items)-1))
	h := p.listHeight()
	p.offset = max(0, min(p.offset, p.cursor), p.cursor-h+1)
	p.offset = min(p.offset, max(0, len(p.items)-h))
	return p, nil
}

// extend selects the playlist under the cursor, moves by d and selects the
// next one too, like shift+arrows in a file manager.
func (p *Picker) extend(d int) {
	if len(p.items) == 0 {
		return
	}
	sel := append([]bool(nil), p.selected...) // a copy: earlier models keep theirs
	sel[p.cursor] = true
	p.cursor = max(0, min(p.cursor+d, len(p.items)-1))
	sel[p.cursor] = true
	p.selected = sel
}

// count returns how many playlists are selected.
func (p Picker) count() int {
	n := 0
	for _, s := range p.selected {
		if s {
			n++
		}
	}
	return n
}

func (p Picker) View() string {
	w := max(p.width-1, 20)
	var b strings.Builder
	b.WriteString(active.Render("Choose playlists to download"))
	b.WriteString("\n\n")

	h := p.listHeight()
	countW := 0
	for _, it := range p.items {
		countW = max(countW, len(fmt.Sprint(it.Tracks)))
	}
	shown := 0
	for i := p.offset; i < len(p.items) && i < p.offset+h; i++ {
		it := p.items[i]
		cursor, box := "  ", dim.Render("[ ]")
		if p.selected[i] {
			box = green.Render("[x]")
		}
		tracks := fmt.Sprintf("%*d tracks", countW, it.Tracks)
		nameW := max(w-2-3-1-2-ansi.StringWidth(tracks), 8)
		name := fillRight(truncate(it.Name, nameW, "…"), nameW)
		if i == p.cursor {
			cursor = cyan.Render("> ")
			name = active.Render(name)
		} else if !p.selected[i] {
			name = dim.Render(name)
		}
		b.WriteString(cursor + box + " " + name + "  " + dim.Render(tracks) + "\n")
		shown++
	}
	b.WriteString(strings.Repeat("\n", max(0, h-shown)))

	b.WriteString(dim.Render(strings.Repeat("─", w)) + "\n")
	tracks := 0
	for i, it := range p.items {
		if p.selected[i] {
			tracks += it.Tracks
		}
	}
	summary := fmt.Sprintf("Selected: %d/%d playlists, %d tracks", p.count(), len(p.items), tracks)
	if len(p.items) > h {
		summary += dim.Render(fmt.Sprintf(" · rows %d–%d of %d", p.offset+1, p.offset+shown, len(p.items)))
	}
	b.WriteString(ansi.Truncate(summary, w, "…") + "\n")
	keys := "↑/↓ - move · ⇧↑/↓ - extend · space - pick · A - all · enter - start · q - quit"
	if p.flash != "" {
		b.WriteString(yellow.Bold(true).Render(ansi.Truncate(p.flash+" · "+keys, w, "…")))
	} else {
		b.WriteString(dim.Render(ansi.Truncate(keys, w, "…")))
	}
	return b.String()
}
