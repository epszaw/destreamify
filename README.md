# destreamify

Turns streaming playlists into local files via Soulseek and shows how much of each playlist you managed to get.

The input is a CSV with playlists (for example, an Exportify export). Search and downloads go through [slskd](https://github.com/slskd/slskd) (REST API). Matching is text-based: artist, title, album, plus a duration check.

> [!IMPORTANT]
> **Purpose and responsibility.** destreamify is made for downloading music that may be legally shared: music under Creative Commons licenses, in the public domain, or music you hold the rights to.
>
> The Soulseek network also contains copyrighted material. You alone are responsible for what you download and share, and for complying with copyright and the laws of your country. The author of this program is not liable for any infringement of rights holders' rights resulting from its use.
>
> The program is provided "as is", without warranty of any kind.

## Quick start

```sh
cp .env.example .env          # fill in SLSK_USERNAME / SLSK_PASSWORD / SLSKD_API_KEY
docker compose up -d          # slskd: http://localhost:5030
go build -o destreamify ./cmd/destreamify

./destreamify check                    # is slskd reachable and logged in to Soulseek?
./destreamify --csv examples/cc.csv    # search + download → ./downloads
./destreamify status                   # coverage per playlist
```

[`examples/cc.csv`](examples/cc.csv) lists Creative Commons tracks (Kevin MacLeod, Nine Inch Nails' *The Slip* and *Ghosts I–IV*, Jonathan Coulton, Brad Sucks and others) with their licenses.

One command searches for the tracks and queues each one for download as soon as it is found. Progress is shown as a live full-screen table:

```
 1. ✓ Kevin MacLeod - Monkeys Spinning Monkeys       mp3 320
 2. ⠋ Kevin MacLeod - Sneaky Snitch                  █████░░░░░░░░  30%  2.1M/7.0M
 3. ⠋ Nine Inch Nails - Discipline                   queued at somepeer, #4
 4. • Nine Inch Nails - 34 Ghosts IV                 found · flac
 5. ✗ Jonathan Coulton - Code Monkey                 all candidates failed
 6. ? Brad Sucks - Making Me Nervous                 not found
 7. · Broke For Free - Night Owl
──────────────────────────────────────────────────────────────────────────
Total: 3/8, Downloaded: 1, Failed: 1, Not found: 1, Time elapsed: 02:42
rows 1–7 of 8 · [ - PgUp, ] - PgDown · f - show [all|search|in progress|done|failed|not found] only
q stop · o - open ./downloads · log: logs.txt
```

| Icon | State |
|---|---|
| `·` | not started yet |
| spinner | searching or downloading; the progress bar appears once bytes are flowing |
| `•` | found, waiting for a free download slot |
| `✓` | downloaded |
| `✗` | every candidate failed (or an error) |
| `?` | not found, or the match is uncertain |

Keys:
- `[` / `]` — page up / down (same as PgUp / PgDn), arrows — one line, Home / End — top / bottom;
- `f` — cycle the filter: all → search (searching) → in progress (found or downloading) → done → failed → not found. The active filter is highlighted in the footer;
- `o` — open the `--output` folder in the file manager (Finder on macOS);
- `q` or Ctrl-C — stop; press again to quit immediately. When everything is done the table stays open for browsing, and `q` closes it.

Errors and the detailed log go to `logs.txt` (`--logs-file` flag). If stdout is not a terminal, one line per finished track is printed instead of the table.

Runs are resumable; the state lives in `destreamify.json`. On the next run:
- tracks already downloaded are skipped;
- tracks found earlier are downloaded without a new search;
- failed tracks are searched again;
- tracks not found are skipped unless `--retry-missing` is passed.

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

## How search works

1. Each track gets a chain of queries: `artist title` → `artist` + title without its subtitle (`Title - Some Subtitle` or `Title (Some Subtitle)` → `Title`) → co-artist + title → title only → `artist album`. The chain stops at the first confident match. The co-artist and title-only queries help when the Soulseek server filters out the artist's name.
2. Every file in the responses gets a score in `0..1`:
   - `0.55·title + 0.35·artist` — fuzzy comparison against the file path; the artist may be in a folder or in the file name;
   - `+0.1` if the duration differs by at most 3 s, `−0.3` if by more than 10 s;
   - `−0.4` for a version mismatch (live, remix, acoustic, cover, sped up…).
3. Status by the best file: `found` (≥ 0.85), `review` (≥ 0.65; shown as `?` with "uncertain match" in the table, download anyway with `--include-review`), `missing`.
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

## Commands

| Command | What it does |
|---|---|
| `--csv <files>` | search + download. Flags: `--output`, `--flat`, `--logs-file`, `--slskd-downloads`, `--retry-missing`, `--include-review`, `--search-concurrency`, `--download-concurrency`, `--queue-timeout`, `--stall-timeout` |
| `check` | slskd and Soulseek connection status; repairs the container if `data/` was removed |
| `status` | coverage table; `--list missing\|review\|failed` lists the tracks |

## Where files go

| Flag | Default | What it does |
|---|---|---|
| `-o`, `--output` | `./downloads` | folder for downloaded files |
| `--flat` | off | put every file into one folder, no subfolders |
| `--slskd-downloads` | `data/slskd/downloads` | where slskd itself writes (docker compose volume); files are moved from there into `--output` |

The CLI creates the `--slskd-downloads` folder if it is missing and checks before starting that slskd really writes there: it drops a probe file and looks for it through the slskd API. If `data/` is deleted or moved while the container is running, slskd loses its folders and stops working. The CLI notices this, recreates the container (`docker compose up -d --force-recreate`), waits for the Soulseek login and carries on. This happens automatically only when `docker-compose.yml` is in the current directory and `--slskd-downloads` is left at its default; otherwise the CLI prints the command to run.

By default files are stored as `<output>/<Artist>/<Album>/<Artist> - <Title>.<ext>`; with `--flat`, as `<output>/<Artist> - <Title>.<ext>`.

## Layout

```
cmd/destreamify     CLI (cobra)
internal/slskd      slskd REST client
internal/match      normalization, path parsing, scoring, queries
internal/pipeline   search and download, retries over candidates, moving files into --output
internal/tui        live table (bubbletea)
internal/results    JSON state (resumable runs)
internal/report     coverage table
internal/tracks     CSV reading
```

## Next

- Spotify OAuth (PKCE) instead of CSV
- `.m3u8` export per playlist
- interactive review of uncertain matches in the TUI
- album mode: grab a whole folder from one peer
- SQLite instead of JSON for large libraries

## License

[Apache License 2.0](LICENSE). The license covers the code of this program, not the music you download with it.
