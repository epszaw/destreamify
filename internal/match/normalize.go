// Package match scores Soulseek file paths against wanted tracks using only
// artist / title / album text and (optionally) duration.
package match

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

func stripDiacritics(s string) string {
	t := transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		return s
	}
	return out
}

// Normalize lowercases s, strips diacritics and punctuation and collapses
// whitespace. Apostrophes are dropped ("don't" -> "dont"), "&" becomes "and".
func Normalize(s string) string {
	s = strings.ToLower(stripDiacritics(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '\'' || r == '’' || r == '`' || r == 'ʼ':
			// drop
		case r == '&':
			b.WriteString(" and ")
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// Tokens returns the normalized words of s.
func Tokens(s string) []string { return strings.Fields(Normalize(s)) }

var reArtistSplit = regexp.MustCompile(`(?i)\s*;\s*|\s+(?:feat\.?|ft\.?|featuring)\s+`)

// PrimaryArtist returns the first artist from a "A; B" or "A feat. B" string.
func PrimaryArtist(s string) string {
	parts := reArtistSplit.Split(s, 2)
	return strings.TrimSpace(parts[0])
}

// Artists splits a "A; B feat. C" string into individual artists.
func Artists(s string) []string {
	var out []string
	for _, p := range reArtistSplit.Split(s, -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var (
	reFeatBracket = regexp.MustCompile(`(?i)\s*[(\[]\s*(?:feat\.?|ft\.?|featuring|with)\s[^)\]]*[)\]]`)
	reFeatInline  = regexp.MustCompile(`(?i)\s+(?:feat\.?|ft\.?|featuring)\s[^(\[\-]*`)
	reBracket     = regexp.MustCompile(`\s*[(\[]([^)\]]*)[)\]]`)
	reDashSuffix  = regexp.MustCompile(`\s+-\s+([^-]*)$`)
)

var noisePhrases = []string{
	"radio edit", "radio version", "single version", "album version", "original mix",
	"original version", "mono", "stereo", "explicit", "clean", "deluxe", "bonus track",
	"official video", "official audio", "official music video", "lyric video", "lyrics",
	"hd", "hq", "mastered",
}

func isNoise(content string) bool {
	n := Normalize(content)
	if n == "" {
		return true
	}
	padded := " " + n + " "
	for _, p := range noisePhrases {
		if strings.Contains(padded, " "+p+" ") {
			return true
		}
	}
	for _, t := range strings.Fields(n) {
		if strings.HasPrefix(t, "remaster") {
			return true
		}
	}
	// Spotify: `Song - From "Some Movie"`
	return strings.HasPrefix(n, "from ")
}

// CleanTitle removes featured artists and decorations that do not change which
// recording a title refers to ("- Remastered 2011", "(Radio Edit)", "[HD]").
// Version markers such as "(Live)" or "- Remix" are kept on purpose.
func CleanTitle(s string) string {
	s = reFeatBracket.ReplaceAllString(s, "")
	s = reFeatInline.ReplaceAllString(s, " ")
	s = reBracket.ReplaceAllStringFunc(s, func(m string) string {
		if isNoise(reBracket.FindStringSubmatch(m)[1]) {
			return ""
		}
		return m
	})
	for {
		m := reDashSuffix.FindStringSubmatchIndex(s)
		if m == nil || !isNoise(s[m[2]:m[3]]) {
			break
		}
		s = s[:m[0]]
	}
	return strings.Join(strings.Fields(s), " ")
}

var reAnyBracket = regexp.MustCompile(`\s*[(\[][^)\]]*[)\]]`)

// BaseTitle is the core of a title: CleanTitle without any " - subtitle" and
// bracketed parts. "Sunflower - Spider-Man: Into the Spider-Verse" -> "Sunflower".
func BaseTitle(s string) string {
	s = CleanTitle(s)
	if i := strings.Index(s, " - "); i > 0 {
		s = s[:i]
	}
	if b := strings.TrimSpace(reAnyBracket.ReplaceAllString(s, "")); b != "" {
		s = b
	}
	return strings.Join(strings.Fields(s), " ")
}

// QueryText turns s into a Soulseek search string: lowercase words separated by
// spaces, no punctuation, single-character words dropped (Soulseek matches all
// words, so fewer and longer words find more).
func QueryText(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	words := strings.Fields(b.String())
	keep := make([]string, 0, len(words))
	for _, w := range words {
		if utf8.RuneCountInString(w) > 1 {
			keep = append(keep, w)
		}
	}
	if len(keep) == 0 {
		return strings.Join(words, " ")
	}
	return strings.Join(keep, " ")
}

// Want is the track we are looking for.
type Want struct {
	Artist   string
	Title    string
	Album    string
	Duration int // seconds, 0 if unknown
}

// Queries returns search strings to try, most specific first.
func Queries(w Want) []string {
	artist := QueryText(PrimaryArtist(w.Artist))
	title := QueryText(CleanTitle(w.Title))
	base := QueryText(BaseTitle(w.Title))
	album := QueryText(BaseTitle(w.Album))

	var qs []string
	add := func(q string) {
		q = strings.Join(strings.Fields(q), " ")
		if q == "" {
			return
		}
		for _, x := range qs {
			if x == q {
				return
			}
		}
		qs = append(qs, q)
	}
	// Soulseek requires every word to match, so long subtitles kill results:
	// fall back to the base title early. The server also silently drops searches
	// containing some artist names (copyright filter, e.g. "weeknd"), hence the
	// co-artist and title-only fallbacks.
	add(artist + " " + title)
	add(artist + " " + base)
	if as := Artists(w.Artist); len(as) > 1 {
		for _, a := range as[1:] {
			add(QueryText(a) + " " + base)
		}
	}
	if utf8.RuneCountInString(base) >= 3 {
		add(base)
	}
	if album != "" && album != base {
		add(artist + " " + album)
	}
	return qs
}
