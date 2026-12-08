# destreamify

Turns playlists into local files via Soulseek and shows how much of each playlist you got. Input: a playlist CSV (e.g. an [Exportify](https://exportify.net) export) or your Spotify data export. Search and downloads go through [slskd](https://github.com/slskd/slskd).

> [!IMPORTANT]
> **Purpose and responsibility.** destreamify is made for downloading music that may be legally shared: music under Creative Commons licenses, in the public domain, or music you hold the rights to.
>
> The Soulseek network also contains copyrighted material. You alone are responsible for what you download and share, and for complying with copyright and the laws of your country. The author of this program is not liable for any infringement of rights holders' rights resulting from its use.
>
> The program is provided "as is", without warranty of any kind.

## Install

Download a binary for Linux, macOS or Windows from [releases](../../releases), or build from source:

```sh
go build -o destreamify ./cmd/destreamify
```

## Usage

```sh
./destreamify dockerfile # only with a bare binary: writes compose.yml and .env.example here
cp .env.example .env    # Soulseek login and slskd API key
docker compose up -d    # starts slskd on http://localhost:5030

./destreamify check                              # slskd up and logged in?
./destreamify --csv examples/sample.csv          # search + download into ./downloads
./destreamify --spotify ~/Downloads/my_spotify_data
./destreamify status                             # coverage per playlist
```

[`examples/sample.csv`](examples/sample.csv) lists Creative Commons tracks to try it on.

**CSV:** needs a header with `artist` and `title`. `album`, `duration` and `playlist` columns are optional. Format details and a prompt for making the list with an AI assistant: [docs/csv.md](docs/csv.md).

**Spotify:** request **Account data** at [spotify.com/account/privacy](https://www.spotify.com/account/privacy/), unpack the archive and pass the folder (or `YourLibrary.json` / `Playlist*.json`). Before downloading, you pick the playlists to fetch. Step by step guide, file contents and limits: [docs/spotify.md](docs/spotify.md).

Progress is a live table:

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
q - stop · ? - help
```

`✓` downloaded, `✗` failed, `?` not found or uncertain, `•` found and waiting for a slot, `‖` paused, `·` not started. `?` lists the keys. The main ones:

- `/` searches titles as you type: `enter` keeps the result, `esc` clears it.
- `tab`/`shift+tab` switch the filter: `all`, `active` (waiting, searching or downloading), `done`, `review` (failed, not found, uncertain or paused).
- `↑`/`↓` or `j`/`k` select a row (`g`/`G` jump to the top/bottom, `[`/`]` or `ctrl+u`/`ctrl+d` page), `space` marks it (marked rows are grey), `shift+↑`/`shift+↓` or `J`/`K` mark while moving, `A` marks all shown rows; `esc` drops the marks and the selection.
- `enter` does what each chosen track needs (the marked ones plus the one under the cursor): retries a failed or not found track, downloads an uncertain match, resumes a paused track, stops waiting in a peer's queue and tries another peer.
- `P` pauses the chosen tracks, or all waiting and running ones when none is chosen (the transfer in slskd is cancelled too). Paused tracks show `‖`; `enter` resumes them.
- With nothing marked or selected, `enter` retries failed and not found tracks and downloads uncertain matches. Resuming and leaving queues only apply to chosen tracks.

Runs are resumable: the next run skips what is already downloaded.

**Other sources:** `--sources soulseek,archive` also searches the [Internet Archive](https://archive.org) for tracks Soulseek does not find. Sources are asked in the given order, and the next one only when the ones before found no confident match. The Internet Archive source only uses items under a Creative Commons license and skips the Live Music Archive (concert recordings). It needs no slskd: `--sources archive` runs without it.

**Whole albums:** with `--album-threshold N`, when at least N of the tracks to search come from one album (same artist and album name), destreamify searches for the album once and downloads the whole folder from one peer: your tracks, the rest of the album, the cover and rip logs. The files keep the peer's names and go into `<output>/<Artist>/<Album>/`. Tracks the folder lacks are searched one by one. One search per album instead of one per track also saves time under the search limit. If the run stops before the extra files arrive, they stay in the slskd downloads folder.

All flags (output folder, formats, quality, timeouts, `--force`, `--include-review`…): `./destreamify --help`.

## Limitations

- **Matching is by text** (artist, title, album, duration), so it can be wrong. Uncertain matches are not downloaded unless you ask for them (`enter` or `--include-review`).
- **Search is slow on purpose:** at most 34 searches per 220 s, because the Soulseek server bans clients that search too often. Large libraries take hours.
- **It depends on peers.** A track is only downloaded if someone online shares it and lets you download it. Forward port `50300/tcp` and share something (`SHARE_DIR` in `.env`), or many peers will refuse.
- **The Spotify export is limited:** it has no durations and contains only playlists you created or collaborate on. Spotify takes up to a few days to send it.
- Needs slskd running (the bundled `docker-compose.yml` is the easy way). Windows builds are untested.

State and logs are kept in `~/.config/destreamify` (`%AppData%\destreamify` on Windows).

## License

[Apache License 2.0](LICENSE). The license covers the code of this program, not the music you download with it.
