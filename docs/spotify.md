# Getting your tracks from Spotify

destreamify reads the copy of your data that Spotify gives you on request. You don't need API keys, developer accounts or third-party services, and it works with free accounts too.

## 1. Request the data

1. Sign in at [spotify.com/account/privacy](https://www.spotify.com/account/privacy/).
2. In the download section, tick **Account data**. You don't need *Extended streaming history* or *Technical log information*: they take longer and contain no playlists.
3. Press **Request data** and confirm the request from the email Spotify sends you.

Spotify then prepares the archive. This usually takes a few days, and you get an email with a download link when it is ready.

## 2. Unpack the archive

The archive (`my_spotify_data.zip`) unpacks into a `Spotify Account Data` folder with many JSON files. destreamify reads only two kinds of them:

| File | Contents | Playlist name in destreamify |
|---|---|---|
| `YourLibrary.json` | Liked Songs. Saved albums, artists and podcasts are ignored | `Liked Songs` |
| `Playlist1.json`, `Playlist2.json`… | playlists you created or collaborate on, including local files added to them. Podcast episodes are skipped | the playlist's own name |

The other files (streaming history, account details and so on) are not read.

## 3. Run destreamify

Pass the unpacked folder, or individual files:

```sh
./destreamify --spotify ~/Downloads/my_spotify_data
./destreamify --spotify YourLibrary.json            # only Liked Songs
./destreamify --spotify Playlist1.json,Playlist2.json
```

Before downloading, a list of the playlists lets you choose what to fetch:

```
Choose playlists to download

  [x] Liked Songs                                          120 tracks
> [ ] CC Focus                                               4 tracks
  [x] CC Rock                                                4 tracks

─────────────────────────────────────────────────────────────────────
Selected: 2/3 playlists, 124 tracks
↑/↓ - move · ⇧↑/↓ - extend · space - pick · A - all · enter - start · q - quit
```

Everything is selected at first. `↑`/`↓` or `j`/`k` move, `shift+↑`/`shift+↓` or `J`/`K` select while moving, `space` toggles a playlist, `A` selects all (or clears all when all are selected), `enter` starts, and `q` quits without downloading. The list is skipped when there is only one playlist, or when the output is not a terminal (then everything is downloaded).

`--spotify` can be combined with `--csv` in one run.

## Limitations

- **Only your own playlists.** Playlists you merely follow (other users', Spotify's editorial and generated ones) are not in the export. To include one, copy its tracks into a playlist of your own in Spotify and request the data again.
- **No durations.** The export has no track lengths, so matching cannot use the duration check for these tracks. Uncertain matches are more likely; they are downloaded only with `enter` in the table or `--include-review`.
- **A snapshot.** The export reflects your library on the day you requested it. For newer changes, request it again.

## File format

[`examples/sample.spotify.json`](../examples/sample.spotify.json) shows the `Playlist1.json` format, using Creative Commons tracks:

```json
{
  "playlists": [
    {
      "name": "CC Rock",
      "items": [
        {
          "track": {
            "trackName": "Discipline",
            "artistName": "Nine Inch Nails",
            "albumName": "The Slip",
            "trackUri": "spotify:track:…"
          },
          "episode": null,
          "localTrack": null
        }
      ]
    }
  ]
}
```

`YourLibrary.json` keeps liked songs as `{"tracks": [{"artist": "…", "album": "…", "track": "…", "uri": "…"}]}`.

If a file is rejected with "not a Spotify export file", Spotify may have changed the format. Please open an issue and include the structure of the file, with the values removed.
