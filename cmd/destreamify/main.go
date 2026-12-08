// Command destreamify finds the tracks of your playlists on Soulseek (via slskd),
// downloads them and reports how much of every playlist you now own offline.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"destreamify/internal/slskd"
	"destreamify/internal/source"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

type globalFlags struct {
	slskdURL   string
	apiKey     string
	state      string
	format     string
	minBitrate int
	auto       float64
}

func (g *globalFlags) formats() (source.Formats, error) { return source.ParseFormats(g.format) }

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// loadDotEnv sets variables from ./.env that are not already in the environment,
// so the CLI picks up the same SLSKD_API_KEY as docker compose.
func loadDotEnv() {
	b, err := os.ReadFile(".env")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			_ = os.Setenv(k, v)
		}
	}
}

func main() {
	loadDotEnv()
	g := &globalFlags{}
	var o runOptions
	root := &cobra.Command{
		Use:   "destreamify (--csv playlist.csv | --spotify my_spotify_data)",
		Short: "Turn streaming playlists into local files via Soulseek",
		Long: `Reads playlists from CSV (columns: artist, title, [album], [duration|duration_ms], [playlist];
Exportify exports work as-is) and/or from a Spotify account data export (YourLibrary.json
with liked songs, Playlist*.json with your playlists, or the unpacked export folder),
searches every track on Soulseek through slskd and downloads it into --output as soon as
it is found. Progress is shown as a live table; details go to the log file. Runs are
resumable: tracks already downloaded are skipped.`,
		Example: `  destreamify --csv examples/sample.csv
  destreamify --csv a.csv,b.csv --format mp3,flac
  destreamify --spotify ~/Downloads/my_spotify_data
  destreamify --spotify YourLibrary.json,Playlist1.json`,
		Version:      version,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if f := cmd.Flag("state"); f != nil && f.Changed {
				return nil
			}
			return migrateLegacyState(g.state, func(format string, args ...any) {
				fmt.Fprintf(os.Stderr, format+"\n", args...)
			})
		},
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(o.csvs) == 0 && len(o.spotify) == 0 {
				return cmd.Help()
			}
			return run(cmd.Context(), g, o)
		},
	}
	f := root.Flags()
	f.StringSliceVar(&o.csvs, "csv", nil, "playlist CSV file(s), comma-separated or repeated")
	f.StringSliceVar(&o.spotify, "spotify", nil, "Spotify account data export: YourLibrary.json, Playlist*.json or the unpacked folder; comma-separated or repeated")
	f.StringVar(&o.logsFile, "logs-file", filepath.Join(dataDir(), logsName), "file for errors and the detailed log")
	f.StringVarP(&o.output, "output", "o", "./downloads", "where to put downloaded files")
	f.BoolVar(&o.flat, "flat", false, "put all files into --output without Artist/Album subfolders")
	f.StringVar(&o.slskdDownloads, "slskd-downloads", "data/slskd/downloads", "slskd downloads directory on this machine (mounted from docker)")
	f.IntVar(&o.searchWorkers, "search-concurrency", 4, "parallel searches")
	f.IntVar(&o.downloadWorkers, "download-concurrency", 6, "parallel downloads")
	f.IntVar(&o.perWindow, "searches-per-window", 34, "max searches per window (Soulseek bans search floods)")
	f.DurationVar(&o.window, "window", 220*time.Second, "search rate limit window")
	f.DurationVar(&o.searchTimeout, "search-timeout", 12*time.Second, "how long peers may answer a search")
	f.Float64Var(&o.reviewTh, "review", 0.65, "score threshold for an uncertain match")
	f.IntVar(&o.maxCands, "max-candidates", 10, "candidates kept per track")
	f.DurationVar(&o.queueTimeout, "queue-timeout", 10*time.Minute, "skip a peer whose queue does not start the transfer in time")
	f.DurationVar(&o.stallTimeout, "stall-timeout", 90*time.Second, "skip a transfer without progress for this long")
	f.IntVar(&o.perPeer, "per-peer", 1, "max simultaneous downloads from one peer")
	f.DurationVar(&o.peerCooldown, "peer-cooldown", 10*time.Minute, "skip a peer this long after it was overwhelmed or unreachable")
	f.BoolVar(&o.retryMissing, "retry-missing", false, "search again tracks that were not found (or uncertain) in earlier runs")
	f.BoolVar(&o.includeReview, "include-review", false, "also download uncertain matches")
	f.StringSliceVar(&o.sources, "sources", []string{"soulseek"}, "where to search and download, most preferred first: soulseek, archive (Internet Archive, Creative Commons items only)")
	f.IntVar(&o.albumThreshold, "album-threshold", 0, "download the whole album folder from one peer when at least N tracks to search are from that album (0 = off)")
	f.BoolVar(&o.force, "force", false, "download again tracks downloaded in earlier runs, overwriting files in --output")
	root.PersistentFlags().StringVar(&g.slskdURL, "slskd-url", envOr("SLSKD_URL", "http://localhost:5030"), "slskd base URL (env SLSKD_URL)")
	root.PersistentFlags().StringVar(&g.apiKey, "api-key", "", "slskd API key (default: env SLSKD_API_KEY or .env)")
	root.PersistentFlags().StringVar(&g.state, "state", filepath.Join(dataDir(), stateName), "state file with search/download results")
	root.PersistentFlags().StringVar(&g.format, "format", "flac,mp3", "allowed formats, best first; * = any other audio format (e.g. mp3,flac,*)")
	root.PersistentFlags().IntVar(&g.minBitrate, "min-bitrate", 192, "drop lossy files below this bitrate in kbps (0 = keep all)")
	root.PersistentFlags().Float64Var(&g.auto, "auto", 0.85, "score threshold for a confident match")

	root.AddCommand(checkCmd(g), statusCmd(g), dockerfileCmd())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func (g *globalFlags) client() *slskd.Client {
	key := g.apiKey
	if key == "" {
		key = os.Getenv("SLSKD_API_KEY")
	}
	return slskd.New(g.slskdURL, key)
}
