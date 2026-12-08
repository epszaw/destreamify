package source

import (
	"fmt"
	"sort"
	"strings"

	"destreamify/internal/results"
)

// IsAudio reports whether ext (lowercase, without dot) is an audio format.
func IsAudio(ext string) bool { return audioExts[ext] }

// audioExts are the extensions considered audio at all.
var audioExts = map[string]bool{
	"flac": true, "mp3": true, "m4a": true, "aac": true, "ogg": true, "opus": true,
	"wav": true, "aiff": true, "aif": true, "alac": true, "ape": true, "wv": true,
}

// Formats is an ordered list of allowed extensions, best first.
// "*" stands for any other audio format at that position.
type Formats []string

// ParseFormats parses "mp3,flac,*".
func ParseFormats(s string) (Formats, error) {
	var f Formats
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p), "."))
		if p == "" || seen[p] {
			continue
		}
		if p != "*" && !audioExts[p] {
			return nil, fmt.Errorf("unknown audio format %q (known: flac, mp3, m4a, aac, ogg, opus, wav, aiff, alac, ape, wv, or * for any)", p)
		}
		seen[p] = true
		f = append(f, p)
	}
	if len(f) == 0 {
		return nil, fmt.Errorf("--format must list at least one format")
	}
	return f, nil
}

// Rank returns the preference index of ext, or -1 if it is not allowed.
func (f Formats) Rank(ext string) int {
	wildcard := -1
	for i, x := range f {
		if x == ext {
			return i
		}
		if x == "*" && wildcard < 0 {
			wildcard = i
		}
	}
	if wildcard >= 0 && audioExts[ext] {
		return wildcard
	}
	return -1
}

// Allows reports whether ext may be downloaded.
func (f Formats) Allows(ext string) bool { return f.Rank(ext) >= 0 }

func (f Formats) String() string { return strings.Join(f, ",") }

// QualityTier orders files of the same format: lower is better.
// Lossless files are all tier 0; lossy files are bucketed by bitrate.
func QualityTier(c results.Candidate) int {
	if c.Lossless() {
		return 0
	}
	switch {
	case c.BitRate >= 300: // 320 CBR
		return 0
	case c.BitRate >= 240: // V0 / 256
		return 1
	case c.BitRate == 0: // unknown
		return 2
	default:
		return 3
	}
}

// Filter drops candidates whose format is not allowed or whose lossy bitrate is
// known to be below minBitrate.
func Filter(cands []results.Candidate, formats Formats, minBitrate int) []results.Candidate {
	out := cands[:0:0]
	for _, c := range cands {
		if !formats.Allows(c.Ext) {
			continue
		}
		if minBitrate > 0 && !c.Lossless() && c.BitRate > 0 && c.BitRate < minBitrate {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Rank orders candidates in place: confident matches (score >= auto) first,
// then by format preference, quality, peer availability and score. Uncertain
// matches follow, ordered by score first.
func Rank(cands []results.Candidate, formats Formats, auto float64) {
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		aa, ba := a.Score >= auto, b.Score >= auto
		if aa != ba {
			return aa
		}
		if aa && a.AlbumFile != b.AlbumFile {
			return a.AlbumFile // the copy from the album folder being downloaded
		}
		if !aa && a.Score != b.Score {
			return a.Score > b.Score
		}
		if pa, pb := formats.Rank(a.Ext), formats.Rank(b.Ext); pa != pb {
			return pa < pb
		}
		if qa, qb := QualityTier(a), QualityTier(b); qa != qb {
			return qa < qb
		}
		if a.FreeSlot != b.FreeSlot {
			return a.FreeSlot
		}
		if a.QueueLength != b.QueueLength {
			return a.QueueLength < b.QueueLength
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.UploadSpeed != b.UploadSpeed {
			return a.UploadSpeed > b.UploadSpeed
		}
		return a.BitRate > b.BitRate
	})
}
