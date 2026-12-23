# Iris

Automates finding, downloading, and organizing media from multiple sources into a clean, ready-to-use library for your streaming setup.

Give it your media service, tell it what you want, and it downloads everything through Real-Debrid and names it so Plex and Jellyfin pick it up.

There's no source built in. Only download what you have the right to.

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

It asks for your TMDB token, Real-Debrid key, service URL and a download folder. After that, just run `iris`.

If something isn't working, run `iris doctor`.

## Commands

| Command | What it does |
|---|---|
| `iris` | Opens the full-screen version |
| `iris search <title>` | Finds a TMDB ID |
| `iris get movie 10331` | Downloads a film |
| `iris get tv <tmdb id> -s 1 -e 2-5` | Downloads episodes |
| `iris add tv <tmdb id>` | Adds to the queue |
| `iris queue` | Shows the queue. Also `retry`, `remove` and `run` |
| `iris missing` | Downloads episodes missing from your library |
| `iris check --fix` | Finds broken files and downloads them again |
| `iris worker install` | Runs the queue in the background |
| `iris config` | Shows your settings |
| `iris profiles` | Shows your profiles |
| `iris hooks list` | Shows your hooks |
| `iris notices` | Shows message clips sent instead of a video |
| `iris update` | Gets the latest version |

Seasons and episodes can be `2`, `1-3`, `1,4`, or `~2` for everything except 2.

Shows finish the first episode before starting the rest, so you can start watching. Use `--priority 3` to do that with the first three, or `--no-priority` to download them all at once.

`--dry-run` shows what would be downloaded and where it would go. `--debug` shows every connection, with keys and links hidden.

## Service format

Iris asks your service for streams here:

```
{service_url}/realdebrid={key}/stream/movie/{imdb id}.json
{service_url}/realdebrid={key}/stream/series/{imdb id}:{season}:{episode}.json
```

The answer looks like `{"streams": [{"name": "1080p", "title": "...", "url": "https://..."}]}`. The quality comes from `name` or `title`.

## Files

```
Film (1968) [10331].mkv
Show [1234]/Season 1/Show - S01E02 - Episode [1234].mkv
```

Downloads go in a `Downloading` folder next to your library, and move over once they're complete. They download in order, so you can watch most files before they finish. Some MP4s won't open until they're done.

If you stop Iris or lose connection, it picks up where it left off.

## Settings

Change them in `iris`, or with `iris config set quality 1080p`.

| Setting | Example | |
|---|---|---|
| `quality` | `1080p` | Uses the next one up if it isn't there, then down |
| `hdr` | `yes` | `yes`, `no`, or a list from `dv`, `hdr10+`, `hdr10` and `hlg` |
| `codecs` | `av1, hevc, h264` | In order, `vp9` works too |
| `audio_languages` | `en, ja` | In order, comes before quality |
| `subtitle_languages` | `en` | In order |
| `parallel` | `3` | Downloads at once |
| `priority` | `1` | Episodes to finish before the rest start |
| `speed_limit` | `10MB/s` | Shared by all downloads |
| `speed_limit_hours` | `08:00-23:00` | When the limit is on, empty for always |

`iris config` shows the rest, including SFTP and proxies. Everything is saved in `~/.config/iris/config.toml`.

## Profiles

Profiles are for when you want different settings for different things:

```bash
iris config set quality 4k --profile tv
```

```bash
iris get movie 10331 --profile tv
```

Anything already in your library is skipped, even in another quality. To keep both, give the profile its own `download_dir`.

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
| `paused` | Stopped or lost connection |
| `resumed` | Carried on |
| `queue-finished` | Nothing left to download |

You can use `IRIS_EVENT`, `IRIS_TITLE`, `IRIS_YEAR`, `IRIS_TYPE`, `IRIS_TMDB_ID`, `IRIS_SEASON`, `IRIS_EPISODE`, `IRIS_QUALITY`, `IRIS_SIZE`, `IRIS_FILE` and `IRIS_ERROR`. The same info is sent as JSON on stdin. Keep the quotes around them, since titles can have anything in them.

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
