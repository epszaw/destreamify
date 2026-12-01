# destreamify

Turns streaming playlists into local files via Soulseek and shows how much of each playlist you managed to get.

The input is a CSV with playlists (for example, an Exportify export) or the account data export you can request from Spotify itself. Search and downloads go through [slskd](https://github.com/slskd/slskd) (REST API). Matching is text-based: artist, title, album, plus a duration check.

> [!IMPORTANT]
> **Purpose and responsibility.** destreamify is made for downloading music that may be legally shared: music under Creative Commons licenses, in the public domain, or music you hold the rights to.
>
> The Soulseek network also contains copyrighted material. You alone are responsible for what you download and share, and for complying with copyright and the laws of your country. The author of this program is not liable for any infringement of rights holders' rights resulting from its use.
>
> The program is provided "as is", without warranty of any kind.

## Install

Prebuilt binaries for Linux, macOS and Windows (amd64 and arm64) are attached to every [release](../../releases), together with `docker-compose.yml`, `.env.example` and `SHA256SUMS`. Unpack the archive and run `./destreamify --version`. Or build from source, as below.

Releases are made by the manual `release` workflow (Actions → release → Run workflow) with a semver version such as `1.2.3` or `1.2.3-rc.1`. It runs the tests, builds the binaries, creates the tag `v<version>` and the release. Versions with a pre-release part are marked as pre-releases.

## Quick start

```sh
cp .env.example .env          # fill in SLSK_USERNAME / SLSK_PASSWORD / SLSKD_API_KEY
docker compose up -d          # slskd: http://localhost:5030
go build -o destreamify ./cmd/destreamify

./destreamify check                     # is slskd reachable and logged in to Soulseek?
./destreamify --csv examples/cc.csv     # search + download → ./downloads
./destreamify --spotify my_spotify_data # or your own Spotify data export
./destreamify status                    # coverage per playlist
```

[`examples/cc.csv`](examples/cc.csv) lists Creative Commons tracks (Kevin MacLeod, Nine Inch Nails' *The Slip* and *Ghosts I–IV*, Jonathan Coulton, Brad Sucks and others) with their licenses.

One command searches for the tracks and queues each one for download as soon as it is found. Progress is shown as a live full-screen table, with the footer pinned to the bottom of the terminal:

```
 1. ✓ Kevin MacLeod - Monkeys Spinning Monkeys       mp3 320
 2. ⠋ Kevin MacLeod - Sneaky Snitch                  █████░░░░░░░░  30%  2.1M/7.0M
 3. ⠋ Nine Inch Nails - Discipline                   queued at somepeer (1/6), #4 · next peer in 7:12
 4. • Nine Inch Nails - 34 Ghosts IV                 found · flac
 5. ✗ Jonathan Coulton - Code Monkey                 all candidates failed
 6. ? Brad Sucks - Making Me Nervous                 uncertain match 0.71 (--include-review)
 7. · Broke For Free - Night Owl
 8. · Chris Zabriskie - Candlepower


──────────────────────────────────────────────────────────────────────────
Total: 3/8, Downloaded: 1, Failed: 1, Review: 1, Not found: 0, Time elapsed: 02:42
[ - PgUp, ] - PgDown · f/F - show [all|search|in progress|done|failed|review|not found] only
q - stop · s - skip queued peer · r - retry failed/not found · i - download uncertain · o - open ./downloads · l - open log ~/.config/destreamify/logs.txt
```

| Icon | State |
|---|---|
| `·` | not started yet |
| spinner | searching or downloading; the progress bar appears once bytes are flowing |
| `•` | found, waiting for a free download slot |
| `✓` | downloaded |
| `✗` | every candidate failed (or an error) |
| `?` | not found, or only an uncertain match (review) |

Keys:
- `[` / `]` — page up / down (same as PgUp / PgDn), arrows — one line, Home / End — top / bottom;
- `f` / `F` (Shift-f) — cycle the filter forward / backward: all → search (searching) → in progress (found or downloading) → done → failed → review (uncertain matches that `--include-review` would download) → not found. The active filter is highlighted in the footer;
- `i` — download the uncertain matches (`?` with "uncertain match", the review filter) from their stored candidates, and from now on download new uncertain matches too, like `--include-review` for the rest of the run;
- `o` — open the `--output` folder in the file manager (Finder on macOS);
- `l` — open the log file in the default app;
- `s` — skip the peers that keep downloads waiting in their upload queue: every download that is queued at a peer and has not received a byte yet moves on to its next candidate right away, as when `--queue-timeout` runs out. The note `next peer in 7:12` shows when that would happen by itself (`give up in` for the last candidate). The hint appears while something is queued;
- `r` — search again every failed (`✗`) and not found (`?`, not review) track and download what is found. Works while the run is going and after it finished; the hint shows up in the footer when there is something to retry;
- `q` or Ctrl-C — stop; press again to quit immediately. When everything is done the table stays open for browsing, and `q` closes it. If something is downloading right now, `q` (and Esc) asks first: `y` confirms, `n` or Esc cancels. Ctrl-C never asks. Transfers already started in slskd may still finish after quitting; the next run picks the files up.

Errors and the detailed log go to `logs.txt` in the [data folder](#data-folder) (`--logs-file` flag). If stdout is not a terminal, one line per finished track is printed instead of the table.

Runs are resumable; the state lives in `destreamify.json` in the [data folder](#data-folder). On the next run:
- tracks already downloaded are skipped (`--force` downloads them again);
- tracks found earlier are downloaded without a new search;
- failed tracks are searched again;
- tracks not found are skipped unless `--retry-missing` is passed.

A track counts as downloaded while its file exists where the earlier run put it, even if that was another `--output`. `--force` downloads every such track again, from the stored candidates (without a new search) when they still match `--format`, and overwrites files already in `--output`. After a `--force` run, everything downloaded is in the current `--output`.

The CLI reads `SLSKD_API_KEY` from `./.env` (or the environment), so it uses the same key as docker compose.

Forward port `50300/tcp` on your router and share at least something (`SHARE_DIR`). Otherwise some peers will be unreachable or refuse to upload to you.

## Input CSV

A header row is required. Required columns: `artist` and `title`. Optional: `album`, `duration` (seconds or `m:ss`), `duration_ms`, `playlist`. Other columns (like `license` in the example) are ignored.

```csv
artist,title,album,license
Kevin MacLeod,Monkeys Spinning Monkeys,,CC BY 4.0
Nine Inch Nails,Discipline,The Slip,CC BY-NC-SA 3.0
Jonathan Coulton,Code Monkey,Thing a Week III,CC BY-NC 3.0
```

Without a `playlist` column, the file name is used as the playlist name. [Exportify](https://exportify.net) exports work as-is. Several files can be passed at once: `--csv liked.csv,running.csv`.

## Spotify export

Spotify gives you a copy of your data without any API keys or third-party services:

1. Open [spotify.com/account/privacy](https://www.spotify.com/account/privacy/), tick **Account data** and request the data.
2. Confirm the request in the email. The archive usually arrives within a few days.
3. Unpack it and pass the folder, or single files, to `--spotify`:

```sh
./destreamify --spotify ~/Downloads/my_spotify_data
./destreamify --spotify YourLibrary.json,Playlist1.json
```

| File | What is read | Playlist name in destreamify |
|---|---|---|
| `YourLibrary.json` | liked songs (`tracks`); saved albums, artists and podcasts are ignored | `Liked Songs` |
| `Playlist1.json`, `Playlist2.json`… | playlists you created or collaborate on, including local files added to them; podcast episodes are skipped | the playlist's own name |

Before the download starts, a full-screen list of the playlists in the input lets you choose what to fetch:

```
Choose playlists to download

  [x] Liked Songs                                          120 tracks
> [ ] CC Focus                                               4 tracks
  [x] CC Rock                                                4 tracks

─────────────────────────────────────────────────────────────────────
Selected: 2/3 playlists, 124 tracks
↑/↓, j/k - move · space - select · enter - start · q - quit
```

Every playlist starts selected. `space` toggles the one under the cursor, `enter` starts the download, `q` or Esc quits without downloading. PgUp/PgDn (`[` / `]`) and Home/End jump through long lists. Playlists from `--csv` files given in the same run are listed too. The list is skipped when there is only one playlist or when stdout is not a terminal; then everything is downloaded.

For a folder, `--spotify` reads `YourLibrary.json` and every `Playlist*.json` in it (or in its `Spotify Account Data` subfolder). Other files of the export are not touched.

The export has no track durations, so the duration check in matching is skipped for these tracks. Playlists you only follow are not in the export: copy their tracks into a playlist of your own in Spotify first.

[`examples/sample.spotify.json`](examples/sample.spotify.json) shows the `Playlist1.json` format: two playlists with the Creative Commons tracks from `examples/cc.csv`, one of them added as a local file.

`--spotify` and `--csv` can be combined in one run.

## How search works

1. Each track gets a chain of queries: `artist title` → `artist` + title without its subtitle (`Title - Some Subtitle` or `Title (Some Subtitle)` → `Title`) → co-artist + title → title only → `artist album`. The chain stops at the first confident match. The co-artist and title-only queries help when the Soulseek server filters out the artist's name.
2. Every file in the responses gets a score in `0..1`:
   - `0.55·title + 0.35·artist` — fuzzy comparison against the file path; the artist may be in a folder or in the file name;
   - `+0.1` if the duration differs by at most 3 s, `−0.3` if by more than 10 s;
   - `−0.4` for a version mismatch (live, remix, acoustic, cover, sped up…).
3. Status by the best file: `found` (≥ 0.85), `review` (≥ 0.65; shown as `?` with "uncertain match" in the table, counted under Review in the footer and listed by the `review` filter; download anyway with `--include-review`), `missing`.
4. Candidates are ranked: confident matches → format (order in `--format`) → quality (mp3 320 → V0/256 → unknown bitrate → lower) → free upload slot → short queue → speed.

The default rate limit is 34 searches per 220 s, as in slsk-batchdl. The Soulseek server bans search spam, so large libraries take a while. Progress is saved after every track: after a stop, the next run continues where it left off.

## Formats and quality

| Flag | Default | What it does |
|---|---|---|
| `--format` | `flac,mp3` | allowed formats, in order of priority. `*` means any other audio format: `--format mp3,flac,*` |
| `--min-bitrate` | `192` | lossy files with a known bitrate below this are dropped |
| `--auto` | `0.85` | confident match threshold |

```sh
./destreamify --csv examples/cc.csv --format mp3,flac   # mp3 first, flac as a fallback
```

Stored candidates are re-filtered by `--format`. If none of them fit, the track is searched again.

## Usage

`destreamify` itself searches and downloads; what to fetch is given by flags:

| Flag | What it does |
|---|---|
| `--csv <files>` | playlist CSV file(s), comma-separated or repeated (see [Input CSV](#input-csv)) |
| `--spotify <paths>` | Spotify export: `YourLibrary.json`, `Playlist*.json` or the unpacked folder (see [Spotify export](#spotify-export)) |

Other flags of the run: `--output`, `--flat`, `--force`, `--logs-file`, `--slskd-downloads`, `--retry-missing`, `--include-review`, `--search-concurrency`, `--download-concurrency`, `--queue-timeout`, `--stall-timeout`. Full list: `./destreamify --help`.

Subcommands:

| Command | What it does |
|---|---|
| `destreamify check` | slskd and Soulseek connection status; repairs the container if `data/` was removed |
| `destreamify status` | coverage table; `--list missing\|review\|failed` lists the tracks |

## Where files go

| Flag | Default | What it does |
|---|---|---|
| `-o`, `--output` | `./downloads` | folder for downloaded files |
| `--flat` | off | put every file into one folder, no subfolders |
| `--slskd-downloads` | `data/slskd/downloads` | where slskd itself writes (docker compose volume); files are moved from there into `--output` |

The CLI creates the `--slskd-downloads` folder if it is missing and checks before starting that slskd really writes there: it drops a probe file and looks for it through the slskd API. If `data/` is deleted or moved while the container is running, slskd loses its folders and stops working. The CLI notices this, recreates the container (`docker compose up -d --force-recreate`), waits for the Soulseek login and carries on. This happens automatically only when `docker-compose.yml` is in the current directory and `--slskd-downloads` is left at its default; otherwise the CLI prints the command to run.

By default files are stored as `<output>/<Artist>/<Album>/<Artist> - <Title>.<ext>`; with `--flat`, as `<output>/<Artist> - <Title>.<ext>`.

## Data folder

destreamify keeps its own files outside the folder you run it from:

| OS | Folder |
|---|---|
| Linux, macOS, other Unix | `$XDG_CONFIG_HOME/destreamify`, by default `~/.config/destreamify` |
| Windows | `%AppData%\destreamify` |

| File | What it is | Flag |
|---|---|---|
| `destreamify.json` | state: search results, candidates, download status | `--state` (also for `status`) |
| `destreamify.json.lock` | stops two runs from using one state at the same time | follows `--state` |
| `logs.txt` | errors and the detailed log | `--logs-file` |

The folder is created on the first run. Older versions kept `destreamify.json` in the current directory: if it is there and the data folder has no state yet, it is moved over automatically. An old `logs.txt` in the current directory is left as is and can be deleted.

Downloaded music (`--output`) and the slskd folders (`data/`, used by docker compose) stay where they were.

## Layout

```
cmd/destreamify     CLI (cobra)
internal/slskd      slskd REST client
internal/match      normalization, path parsing, scoring, queries
internal/pipeline   search and download, retries over candidates, moving files into --output
internal/tui        live table (bubbletea)
internal/results    JSON state (resumable runs)
internal/report     coverage table
internal/tracks     input reading: CSV, Spotify export
```

## Next

- Spotify OAuth (PKCE) as an alternative to the export
- `.m3u8` export per playlist
- interactive review of uncertain matches in the TUI
- album mode: grab a whole folder from one peer
- SQLite instead of JSON for large libraries

## License

[Apache License 2.0](LICENSE). The license covers the code of this program, not the music you download with it.
