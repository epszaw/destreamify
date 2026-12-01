// Package report renders coverage summaries.
package report

import (
	"fmt"
	"io"
	"text/tabwriter"

	"destreamify/internal/results"
)

type counts struct {
	total, found, review, missing, other, got, lossless int
}

func (c *counts) add(r results.Result) {
	c.total++
	switch r.Status {
	case results.Found, results.Failed:
		c.found++
	case results.Downloaded:
		c.found++
		c.got++
	case results.Review:
		c.review++
	case results.Missing:
		c.missing++
	default:
		c.other++
	}
	if r.Status == results.Downloaded || r.Status == results.Found {
		if b := r.Best(); b != nil && b.Lossless() {
			c.lossless++
		}
	}
}

func pct(n, d int) string {
	if d == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(d))
}

// Coverage writes a per-playlist table plus a de-duplicated total.
//
//	FOUND    = a confident match exists (incl. downloaded and failed downloads)
//	GOT      = file is in the library
//	LOSSLESS = found/downloaded tracks whose chosen file is lossless
func Coverage(w io.Writer, f *results.File) {
	var order []string
	per := map[string]*counts{}
	unique := map[string]results.Result{}
	var uniqueOrder []string

	for _, r := range f.Results {
		p := r.Track.Playlist
		if per[p] == nil {
			per[p] = &counts{}
			order = append(order, p)
		}
		per[p].add(r)
		k := r.Track.Key()
		if _, seen := unique[k]; !seen {
			uniqueOrder = append(uniqueOrder, k)
		}
		unique[k] = r
	}
	var total counts
	for _, k := range uniqueOrder {
		total.add(unique[k])
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "PLAYLIST\tTRACKS\tFOUND\tREVIEW\tMISSING\tPENDING/ERR\tGOT\tFOUND %\tGOT %\tLOSSLESS\t")
	row := func(name string, c *counts) {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t\n",
			name, c.total, c.found, c.review, c.missing, c.other, c.got,
			pct(c.found, c.total), pct(c.got, c.total), pct(c.lossless, c.found))
	}
	for _, p := range order {
		name := p
		if name == "" {
			name = "(none)"
		}
		row(name, per[p])
	}
	if len(order) > 1 {
		fmt.Fprintln(tw, "\t\t\t\t\t\t\t\t\t\t")
		row("TOTAL (unique)", &total)
	}
	tw.Flush()
}

// List prints tracks with the given status.
func List(w io.Writer, f *results.File, status results.Status) {
	seen := map[string]bool{}
	for _, r := range f.Results {
		if r.Status != status || seen[r.Track.Key()] {
			continue
		}
		seen[r.Track.Key()] = true
		line := fmt.Sprintf("%s - %s", r.Track.Artist, r.Track.Title)
		if r.Track.Album != "" {
			line += "  [" + r.Track.Album + "]"
		}
		if b := r.Best(); b != nil {
			line += fmt.Sprintf("\n    %.2f  %s  %s", b.Score, b.Username, b.Filename)
		}
		if r.Error != "" {
			line += "\n    error: " + r.Error
		}
		fmt.Fprintln(w, line)
	}
}
