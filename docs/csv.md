# Track list CSV

`destreamify --csv tracks.csv` reads a plain CSV file. You can write it by hand, export it with [Exportify](https://exportify.net), or ask an AI assistant to make one. This page is the format reference, and it ends with a prompt you can paste into an assistant.

## Format

- UTF-8 text, comma-separated, one header row, then one track per row.
- Values that contain a comma or a double quote go in double quotes, and a quote inside is doubled: `"Crosby, Stills & Nash"`, `"Song ""Nickname"""`.
- Column names are case-insensitive and can be in any order. Unknown columns are ignored, so you can keep notes like `license` or `source`.

| Column | Required | Contents |
|---|---|---|
| `artist` | yes | Artist as credited on the release. Separate several artists with `; ` (`Artist A; Artist B`). A comma is **not** a separator, because many names contain one. |
| `title` | yes | Track title as released. |
| `album` | no | Album or single the track is on. Helps tell apart versions of the same song. |
| `duration` | no | Length as `245` (seconds), `4:05` or `1:02:03`. `duration_ms` (milliseconds) works too. |
| `playlist` | no | Playlist the track belongs to. `destreamify status` reports coverage per playlist. If empty, the file name is used (`tracks.csv` → `tracks`). |

Other header names are accepted for Exportify and similar exports, such as `Artist Name(s)`, `Track Name`, `Album Name` and `Track Duration (ms)`.

Rows without an artist or a title are skipped. A track listed twice (in two playlists, say) is searched and downloaded once.

## How the values are used

Matching compares the text of your row with the file names peers share, so accurate values matter more than complete ones:

- **Leave a value empty rather than guess.** A wrong album or a duration that is more than 10 s off lowers the score, while an empty one is just not checked.
- **Version words count.** `Live`, `Remix`, `Acoustic`, `Instrumental`, `Demo`, `Extended` and similar words must appear in the title only when you want that version. `Song` and `Song (Live)` are different tracks.
- **Decorations are ignored**, so they may stay or go: `(Remastered 2011)`, `- Radio Edit`, `(Explicit)`, `[HD]`, and featured artists in the title (`Song (feat. X)`).
- **Featured artists** can go in the `artist` column as `Main Artist feat. Guest` or `Main Artist; Guest`. Only the first artist is used for de-duplication.

## Example

```csv
artist,title,album,duration,playlist,license
Kevin MacLeod,Monkeys Spinning Monkeys,,2:05,CC Focus,CC BY 4.0
Nine Inch Nails,Discipline,The Slip,4:19,CC Rock,CC BY-NC-SA 3.0
Jonathan Coulton,Code Monkey,Thing a Week Three,,CC Rock,CC BY-NC 3.0
```

[`examples/sample.csv`](../examples/sample.csv) is a longer list of Creative Commons tracks.

## Prompt for AI assistants

Paste this into an AI assistant and replace the last line with your request:

````text
Make a CSV track list for destreamify.

Output only the CSV in one ```csv code block, nothing else in the block.

Format:
- UTF-8, comma-separated, first row is the header: artist,title,album,duration,playlist,license
- One track per row. Quote a value with double quotes if it contains a comma or a quote; double quotes inside it.
- artist: as credited on the release. Separate several artists with "; ", never with a comma.
- title: exactly as released. Keep version words (Live, Remix, Acoustic, Instrumental, Demo, Extended) only when that version is meant. Leave out "feat." guests, "Remastered", "Radio Edit".
- album: the original album or single. Leave it empty if you are not sure.
- duration: length as m:ss. Leave it empty if you are not sure of it within a few seconds.
- playlist: a short name grouping the tracks, the same for every row of one list.
- license: the track's license, e.g. "CC BY 4.0" or "public domain".

Rules:
- Only list tracks that really exist under that artist and title. Never invent or guess a track; leave out anything you cannot confirm.
- Only list music that may be legally shared: Creative Commons, public domain, or released for free download by the artist. Fill in the license column for every row.
- An empty value is better than a wrong one.

Request: 20 Creative Commons ambient tracks for focus.
````

Save the result as a `.csv` file, then:

```sh
./destreamify --csv focus.csv
```

Check the list before you run it: assistants can still invent tracks or get licenses wrong. Tracks that do not exist end up as *not found*.
