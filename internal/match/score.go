package match

import (
	"regexp"
	"sort"
	"strings"
)

// ---------------------------------------------------------------- similarity

func levenshtein(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// Ratio is the normalized Levenshtein similarity of two strings in [0,1].
func Ratio(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1
	}
	return 1 - float64(levenshtein(ra, rb))/float64(max(len(ra), len(rb)))
}

func sortedJoin(ts []string) string {
	c := append([]string(nil), ts...)
	sort.Strings(c)
	return strings.Join(c, " ")
}

// TokenSortRatio compares two token lists ignoring word order.
func TokenSortRatio(a, b []string) float64 {
	return Ratio(sortedJoin(a), sortedJoin(b))
}

// TokenSetRatio is fuzzywuzzy's token_set_ratio: 1.0 when one token set is a
// subset of the other.
func TokenSetRatio(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	sa, sb := toSet(a), toSet(b)
	var inter, da, db []string
	for t := range sa {
		if sb[t] {
			inter = append(inter, t)
		} else {
			da = append(da, t)
		}
	}
	for t := range sb {
		if !sa[t] {
			db = append(db, t)
		}
	}
	i := sortedJoin(inter)
	ca := strings.TrimSpace(i + " " + sortedJoin(da))
	cb := strings.TrimSpace(i + " " + sortedJoin(db))
	return max(Ratio(i, ca), Ratio(i, cb), Ratio(ca, cb))
}

func toSet(ts []string) map[string]bool {
	m := make(map[string]bool, len(ts))
	for _, t := range ts {
		m[t] = true
	}
	return m
}

func containsAll(set map[string]bool, ts []string) bool {
	for _, t := range ts {
		if !set[t] {
			return false
		}
	}
	return true
}

// removeTokens removes one occurrence of every token in rm from ts, but only if
// all of them are present, and never removes tokens listed in keep.
func removeTokens(ts, rm []string, keep map[string]bool) []string {
	if len(rm) == 0 || !containsAll(toSet(ts), rm) {
		return ts
	}
	drop := map[string]int{}
	for _, t := range rm {
		if !keep[t] {
			drop[t]++
		}
	}
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		if drop[t] > 0 {
			drop[t]--
			continue
		}
		out = append(out, t)
	}
	return out
}

// ---------------------------------------------------------------- paths

// Path is a parsed Soulseek file path such as
// `@@share\Music\Artist\2011 - Album\03 - Title.flac`.
type Path struct {
	Dirs    []string // directories, share root dropped
	Dir     string   // immediate parent directory (usually the album)
	RawStem string   // file name without extension
	Stem    string   // RawStem without a leading track number
	Ext     string   // lowercase extension without dot
}

var reTrackNo = regexp.MustCompile(`^\s*(?:\d{1,2}[-.])?(?:[a-dA-D]?\d{1,3})\s*[.\-_)]\s*|^\s*\d{2,3}\s+`)

// ParsePath splits a remote path on both separators.
func ParsePath(p string) Path {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' })
	if len(parts) > 0 && strings.HasPrefix(parts[0], "@@") {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return Path{}
	}
	file := parts[len(parts)-1]
	out := Path{Dirs: parts[:len(parts)-1]}
	if len(out.Dirs) > 0 {
		out.Dir = out.Dirs[len(out.Dirs)-1]
	}
	if i := strings.LastIndexByte(file, '.'); i > 0 && len(file)-i <= 6 {
		out.Ext = strings.ToLower(file[i+1:])
		file = file[:i]
	}
	out.RawStem = file
	out.Stem = strings.TrimSpace(reTrackNo.ReplaceAllString(file, ""))
	if out.Stem == "" {
		out.Stem = file
	}
	return out
}

// ---------------------------------------------------------------- markers

// Markers that indicate a different recording than the "plain" one.
var titleMarkers = map[string]string{
	"live": "live", "remix": "remix", "rmx": "remix", "remixed": "remix", "rework": "remix",
	"bootleg": "remix", "acoustic": "acoustic", "unplugged": "acoustic",
	"instrumental": "instrumental", "karaoke": "karaoke", "cover": "cover",
	"nightcore": "nightcore", "demo": "demo", "extended": "extended", "acapella": "acapella",
	"mashup": "mashup", "reprise": "reprise", "slowed": "slowed", "reverb": "slowed",
	"sped": "sped", "8d": "8d",
}

// Album folders are noisier ("Extended Edition"), so only strong markers count.
var albumMarkers = map[string]string{
	"live": "live", "unplugged": "acoustic", "acoustic": "acoustic",
	"instrumental": "instrumental", "instrumentals": "instrumental",
	"karaoke": "karaoke", "remixes": "remix",
}

func markers(title, album string) map[string]bool {
	m := map[string]bool{}
	for _, t := range Tokens(title) {
		if k, ok := titleMarkers[t]; ok {
			m[k] = true
		}
	}
	for _, t := range Tokens(album) {
		if k, ok := albumMarkers[t]; ok {
			m[k] = true
		}
	}
	return m
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- score

// Weights and penalties.
const (
	wTitle  = 0.55
	wArtist = 0.35

	durationBonus   = 0.10 // |Δ| <= 3s
	durationPenalty = -0.30
	markerPenalty   = -0.40
)

// Score explains how a candidate file was scored.
type Score struct {
	Title    float64 `json:"title"`
	Artist   float64 `json:"artist"`
	Duration float64 `json:"duration"`
	Markers  float64 `json:"markers"`
	Total    float64 `json:"total"`
}

// Rate scores a remote file path (and its length in seconds, 0 if unknown)
// against the wanted track. Total is in [0,1].
func Rate(w Want, filename string, length int) Score {
	p := ParsePath(filename)
	artistTok := Tokens(PrimaryArtist(w.Artist))
	titleTok := Tokens(CleanTitle(w.Title))
	baseTok := Tokens(BaseTitle(w.Title))
	albumTok := Tokens(CleanTitle(w.Album))
	titleSet := toSet(titleTok)

	var s Score

	// Title: compare full and base title against the file name with artist/album
	// words removed. Version markers are judged separately below.
	for _, stem := range []string{p.Stem, p.RawStem} {
		st := Tokens(CleanTitle(stem))
		st = removeTokens(st, artistTok, titleSet)
		if rest := removeTokens(st, albumTok, titleSet); len(rest) > 0 {
			st = rest
		}
		for _, want := range [][]string{titleTok, baseTok} {
			t := 0.6*TokenSortRatio(want, st) + 0.4*TokenSetRatio(want, st)
			s.Title = max(s.Title, t)
		}
	}

	// Artist: anywhere in the path (folder or file name).
	if len(artistTok) == 0 {
		s.Artist = 1
	} else {
		all := map[string]bool{}
		segs := append(append([]string(nil), p.Dirs...), p.RawStem)
		for _, seg := range segs {
			for _, t := range Tokens(seg) {
				all[t] = true
			}
		}
		if containsAll(all, artistTok) {
			s.Artist = 1
		} else {
			best := 0.0
			for _, seg := range segs {
				best = max(best, TokenSetRatio(artistTok, Tokens(seg)))
			}
			s.Artist = 0.9 * best
		}
	}

	if w.Duration > 0 && length > 0 {
		d := w.Duration - length
		if d < 0 {
			d = -d
		}
		switch {
		case d <= 3:
			s.Duration = durationBonus
		case d > 10:
			s.Duration = durationPenalty
		}
	}

	if !sameSet(markers(w.Title, w.Album), markers(p.RawStem, p.Dir)) {
		s.Markers = markerPenalty
	}

	s.Total = wTitle*s.Title + wArtist*s.Artist + s.Duration + s.Markers
	s.Total = min(max(s.Total, 0), 1)
	return s
}
