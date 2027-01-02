# Iris

Automates finding, downloading, and organizing media from multiple sources into a clean, ready-to-use library for your streaming setup.

Give it a Stremio add-on, tell it what you want, and it downloads and names everything so Plex and Jellyfin pick it up.

## Sources

Iris doesn't host or include any media, and there's no source built in. You add your own.

Public domain add-ons:

- [Archive.org](https://stremio-addons.net/addons/archive.org), tested with A Trip to the Moon (1902) and The Great Train Robbery (1903)
- [Public Domain Movies](https://caching.stremio.net/publicdomainmovies.now.sh/manifest.json) by Stremio, which uses torrents

Archive.org matches by title, so you can end up with a different film, or one that isn't public domain. If you're not sure, look it up on [archive.org](https://archive.org) first.

## Intended use

Iris is for media you have the right to download, like public domain films, your own files, or anything you have permission for. Public domain rules are different in every country, so check yours.

Don't use it for piracy. Issues asking for help with pirated media or pirate sources will be closed.

## Install

macOS and Linux:

```bash
curl -fL "https://github.com/caelen-cater/iris/releases/latest/download/iris-$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')" -o iris
```

```bash
sudo mkdir -p /usr/local/bin && sudo install -m 755 iris /usr/local/bin/iris && rm iris
```

Windows: download the `.exe` from the [latest release](https://github.com/caelen-cater/iris/releases/latest).

Or build it with Go 1.26 or later:

```bash
go build ./cmd/iris
```

## Setup

```bash
iris setup
```

It asks for your [Nomdex key](https://nomdex.org/keys), a Stremio add-on and a download folder. After that, just run `iris`.

If something isn't working, run `iris doctor`.

## Commands

| Command | What it does |
|---|---|
| `iris` | Opens the full-screen version |
| `iris search <title or id>` | Finds a film or show |
| `iris get 1p9qs3jb` | Downloads a film or show |
| `iris get <id> -s 1 -e 2-5` | Downloads episodes |
| `iris add <id>` | Adds to the queue |
| `iris queue` | Shows the queue. Also `pause`, `resume`, `retry`, `remove` and `run` |
| `iris missing` | Downloads episodes missing from your library |
| `iris check --fix` | Finds broken files and downloads them again |
| `iris services` | Shows your add-ons. Also `add`, `for` and `remove` |
| `iris mirrors` | Shows where finished files are sent. Also `add` and `remove` |
| `iris worker install` | Runs the queue in the background |
| `iris config` | Shows your settings |
| `iris profiles` | Shows your profiles |
| `iris hooks list` | Shows your hooks |
| `iris notices` | Shows message clips sent instead of a video |
| `iris update` | Gets the latest version |

You can do all of this in the full-screen version too. Go down to a download and press Enter to pause it, watch it early, find the file, cancel it or see its details. Picking something from the search shows its poster and details first, and you can change things like the quality or folder for just that download. Posters are real pictures in iTerm2, WezTerm, kitty and Ghostty, and coloured blocks everywhere else.

Seasons and episodes can be `2`, `1-3`, `1,4`, or `~2` for everything except 2.

Shows finish the first episode before starting the rest, so you can start watching. Use `--priority 3` to do that with the first three, or `--no-priority` to download them all at once.

`--dry-run` shows what would be downloaded and where it would go. `--debug` shows every connection, with keys and links hidden.

## Services

```bash
iris services add https://example.com/manifest.json
```

Any Stremio add-on works, with direct links or torrents. If the add-on has a settings page, set it up there first and copy the link it gives you, including your debrid key if it needs one.

You can add more than one. Iris checks all of them, and your order decides who goes first when they have the same quality. If one doesn't have it or is down, the others get used.

If one only has films or shows, add it with `--for movies` or `--for tv` and it won't get asked for anything else. You can change that later:

```bash
iris services for 2 tv
```

## Torrents

Iris downloads torrents by itself, so you don't need another app. Everyone else in the torrent can see your IP address, and Iris uploads to them at up to 1 MB/s until your download is done.

If you set a proxy, torrents only go through that, so people see its IP address and not yours:

```bash
iris config set proxy
```

A `socks5` proxy that does UDP is best. Without UDP, Iris finds fewer people, and some torrents won't work at all. `iris doctor` tells you if yours does it.

## Search

Iris searches [Nomdex](https://nomdex.org), and `search_key` is your Nomdex key. Everything on there has its own ID, like `1p9qs3jb`, so one ID is always one film or show.

IDs and links from IMDb, TMDB and other sites work too, like `tt0063350` or `tmdb:movie:10331`. TMDB can use the same number for a film and a show, so if you search for just the number you might get both.

You can use your own server instead, like one that only shows what your service has:

```bash
iris config set search_url https://example.com/v1
```

It has to be [Nomdex compatible](https://nomdex.org/docs/compatibility) and have search. Changing the server removes the old key, so your Nomdex key never gets sent to it. If the new one needs a key, set `search_key` again.

## Quality

By default you get the highest quality there is. If you pick one with `--quality`, you only get that one. If it's not there, Iris stops and shows what is.

It tries up to 5 copies before giving up on a quality, and skips videos that are way too short, since those are usually trailers or the wrong film.

## Files

```
Movies/Film (1968) [1p9qs3jb]/Film (1968) [1p9qs3jb].mkv
TV Shows/Show [ex4mp7e5]/Season 1/Show - S01E02 - Episode [ex4mp7e5].mkv
```

Each type has its own folder, so you can give each one to a different media server. Anything you already had stays where it is, and new episodes go with the rest of the show.

Downloads go in a `Downloading` folder next to your library, and move over once they're complete. They download in order, so you can watch most files before they finish. Some MP4s won't open until they're done.

If you stop Iris or lose connection, it picks up where it left off.

## Mirrors

Iris can send finished files somewhere else, like a NAS or cloud storage. SFTP and anything S3 compatible works, including AWS, Backblaze B2, Cloudflare R2, Wasabi and MinIO.

```bash
iris mirrors add nas
```

It asks for the details and tests them. For S3, the address looks like this:

| Service | Address |
|---|---|
| AWS | Leave it empty |
| Backblaze B2 | `s3.us-west-004.backblazeb2.com` |
| Cloudflare R2 | `<account id>.r2.cloudflarestorage.com` |
| MinIO at home | `http://nas.local:9000` |

You can add as many as you want. Every file goes to all of them, and the one on your computer is deleted once they all have it. If one is down, the file stays on your computer, and running it again only sends it to the one that missed it.

Adding a new mirror doesn't copy over what's already on the others. S3 uploads go through your proxy if you have one, SFTP doesn't.

## Settings

Change them in `iris`, or with `iris config set quality 1080p`.

| Setting | Example | |
|---|---|---|
| `quality` | `1080p` | `best` for the highest |
| `hdr` | `yes` | `yes`, `no`, or a list from `dv`, `hdr10+`, `hdr10` and `hlg` |
| `codecs` | `av1, hevc, h264` | In order, `vp9` works too |
| `audio_languages` | `en, ja` | In order, comes before quality. `eng` and `english` work too |
| `subtitle_languages` | `en` | In order |
| `parallel` | `3` | Downloads at once |
| `priority` | `1` | Episodes to finish before the rest start |
| `speed_limit` | `10MB/s` | Shared by all downloads |
| `speed_limit_hours` | `08:00-23:00` | When the limit is on, empty for always |

MKV and MP4 files play in those languages by default, as long as they're in the file.

`iris config` shows the rest, including proxies. Everything is saved in `~/.config/iris/config.toml`.

## Profiles

Profiles are for when you want different settings for different things:

```bash
iris config set quality 4k --profile tv
```

```bash
iris get movie 775 --profile tv
```

Anything already in your library is skipped, even in another quality. To keep both, give the profile its own `download_dir`.

## Pausing

`iris queue pause` pauses everything, and `iris queue pause 3` only pauses item 3. `iris queue resume` works the same way.

## Hooks

Run your own commands when something happens. They go in the config file:

```toml
[hooks]
finished = ["~/bin/scan-library.sh", 'echo "$IRIS_TITLE" >> ~/downloaded.txt']
ready = ['vlc "$IRIS_FILE" &']
```

| Event | When |
|---|---|
| `added` | Added to the queue |
| `started` | Download started |
| `ready` | Enough is downloaded to start watching |
| `finished` | Download finished and in your library |
| `failed` | Download failed |
| `paused` | Paused, stopped or lost connection |
| `resumed` | Carried on |
| `queue-finished` | Nothing left to download |

You can use `IRIS_EVENT`, `IRIS_TITLE`, `IRIS_YEAR`, `IRIS_TYPE`, `IRIS_ID`, `IRIS_TMDB_ID`, `IRIS_SEASON`, `IRIS_EPISODE`, `IRIS_QUALITY`, `IRIS_SIZE`, `IRIS_FILE` and `IRIS_ERROR`. The same info is sent as JSON on stdin. Keep the quotes around them, since titles can have anything in them.

Hooks use `sh`, or PowerShell on Windows. They get 30 seconds, which you can change with `hook_timeout`. Test them with `iris hooks test finished`, or skip them with `--no-hooks`.

## Scripts

Add `--json` to get one JSON object per line. Errors go to stderr.

| Exit code | Meaning |
|---|---|
| 0 | Worked |
| 1 | Failed |
| 2 | Wrong command or settings |
| 130 | Stopped, run it again to carry on |

## Licence

Apache 2.0
