package tui

import (
	"strings"

	"github.com/mattn/go-runewidth"
	"github.com/rivo/uniseg"
)

// Terminals disagree on how wide emoji are: some draw a grapheme cluster
// ("❤️", a flag) in two cells, others add up its code points, so a flag takes
// four cells and "❤️" one or two. A line that comes out wider than the screen
// wraps, and the renderer then leaves stale lines behind. So plain text from
// outside (titles, notes, playlist names) is measured with the widest of both
// views: on some terminals a line ends a few cells short, but it never wraps.

// textWidth returns how many cells plain text s takes at most.
func textWidth(s string) int {
	w, state := 0, -1
	for s != "" {
		var c string
		var cw int
		c, s, cw, state = uniseg.FirstGraphemeClusterInString(s, state)
		w += clusterWidth(c, cw)
	}
	return w
}

// clusterWidth returns the widest guess for a grapheme cluster c that uniseg
// measures as gw cells.
func clusterWidth(c string, gw int) int {
	sum := 0
	for _, r := range c {
		if r >= 0x1F1E6 && r <= 0x1F1FF { // regional indicator: half a flag
			sum += 2
		} else {
			sum += runewidth.RuneWidth(r)
		}
	}
	return max(gw, sum)
}

// truncate cuts plain text s to at most w cells, ending it with tail when cut.
func truncate(s string, w int, tail string) string {
	if textWidth(s) <= w {
		return s
	}
	room := w - textWidth(tail)
	var b strings.Builder
	used, state := 0, -1
	for s != "" {
		c, rest, cw, next := uniseg.FirstGraphemeClusterInString(s, state)
		cw = clusterWidth(c, cw)
		if used+cw > room {
			break
		}
		b.WriteString(c)
		used += cw
		s, state = rest, next
	}
	return b.String() + tail
}

// truncateLeft drops at least n cells from the start of plain text s.
func truncateLeft(s string, n int) string {
	dropped, state := 0, -1
	for s != "" && dropped < n {
		var cw int
		var c string
		c, s, cw, state = uniseg.FirstGraphemeClusterInString(s, state)
		dropped += clusterWidth(c, cw)
	}
	return s
}

// fillRight pads plain text s with spaces to w cells.
func fillRight(s string, w int) string {
	if d := w - textWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}
