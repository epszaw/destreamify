package tui

import "testing"

func TestTextWidth(t *testing.T) {
	for s, want := range map[string]int{
		"abc": 3, "Мои": 3, "☕": 2, "❤": 1,
		"❤️": 2, // two cells as a grapheme, one as code points: the wider
		"🇪🇸": 4, // two cells as a grapheme, four as code points
		"":   0,
	} {
		if got := textWidth(s); got != want {
			t.Errorf("textWidth(%q) = %d, want %d", s, got, want)
		}
	}
	if got := truncate("ab🇪🇸cd", 5, "…"); got != "a…" && got != "ab…" {
		t.Errorf("truncate: %q", got)
	}
	if got := truncate("ab🇪🇸cd", 7, "…"); got != "ab🇪🇸…" {
		t.Errorf("truncate keeps the flag whole: %q", got)
	}
	if got := truncate("abc", 3, "…"); got != "abc" {
		t.Errorf("truncate fits: %q", got)
	}
	if got := truncateLeft("🇪🇸abc", 2); got != "abc" {
		t.Errorf("truncateLeft drops the whole flag: %q", got)
	}
	if got := fillRight("❤️", 4); got != "❤️  " {
		t.Errorf("fillRight: %q", got)
	}
}
