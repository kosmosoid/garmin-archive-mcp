# garmin-archive-mcp

English | [Русский](README.ru.md)

Keep your Garmin Connect history in a local SQLite database and let Claude answer questions about it over [MCP](https://modelcontextprotocol.io).

- **Archive.** Every API response is stored as raw JSON, with all its versions. Activities you delete in Garmin stay in the archive.
- **Queryable.** Raw data is flattened into tables for days, sleep, HRV, weight, VO₂ max, activities, laps and FIT records.
- **Local.** One Go binary, no Cgo, no server of its own. It reads from Garmin and never writes to it.
- **Tells you when it breaks.** An expired key or repeated failures raise a macOS notification and a warning in MCP answers.

Once connected, you can ask things like:

> How did I sleep this week compared with my usual?
>
> Is my resting heart rate trending down since September?
>
> Break down yesterday's run lap by lap.

MCP answers go to the client you connect, so your health data reaches that client's model provider.

## Requirements

- macOS 12 or newer, Apple Silicon or Intel. Notifications and scheduling use `osascript` and `launchd`; other systems are untested.
- A Garmin Connect account and a Personal API key.

## Quick start

**1. Install**

```sh
curl -fsSL https://raw.githubusercontent.com/kosmosoid/garmin-archive-mcp/main/install.sh | sh
```

This downloads the [latest release](https://github.com/kosmosoid/garmin-archive-mcp/releases/latest), verifies its checksum and installs the program without `sudo`. Run it again to update.

With Go 1.26.4 or newer you can build it yourself: `go install github.com/kosmosoid/garmin-archive-mcp/cmd/garmin-archive-mcp@latest`.

**2. Save your API key**

Create a key at [connect.garmin.com/app/settings/personalApiToken](https://connect.garmin.com/app/settings/personalApiToken), copy it, then run:

```sh
mkdir -p ~/.config/garmin
(umask 077; pbpaste > ~/.config/garmin/connect-personal-api-key)
```

**3. Download your data**

```sh
garmin-archive-mcp sync
garmin-archive-mcp status
```

One run makes up to 500 requests, at most one per second. History is fetched in portions: repeat `sync` until `status` shows `done` for every endpoint, or let the scheduled job do it.

**4. Connect Claude Code**

```sh
claude mcp add garmin-archive-mcp -- "$(command -v garmin-archive-mcp)" mcp
```

Any other MCP client works too: have it start `garmin-archive-mcp mcp` over stdio.

**5. Sync automatically (optional)**

```sh
garmin-archive-mcp install-launchd
```

This writes a launchd agent that syncs every 30 minutes and at login, and prints the `launchctl` command that enables it. It does not run that command for you.

## Commands

| Command | What it does |
|---|---|
| `sync` | Downloads new data and updates the tables |
| `status` | Shows freshness, backfill progress and recent errors |
| `mcp` | Serves the archive over MCP (stdio) |
| `rebuild` | Recreates the tables from the raw archive and re-parses every FIT file |
| `install-launchd` | Writes the launchd agent for scheduled syncs |
| `version` | Prints the version |

### `sync` flags

| Flag | Meaning |
|---|---|
| `--budget N` | Maximum number of API requests for this run (default 500) |
| `--since YYYY-MM-DD` | Do not backfill past this date |
| `--full` | Download everything again, ignoring backfill progress |
| `--reconcile` | Check the whole activity list against Garmin |
| `--api-key-file PATH` | Read the API key from this file |

`--full` **cannot resume.** Each run starts again from the newest dates, so with a small budget it may never reach old history. Give it enough for everything (`--full --budget 20000`, several hours) or limit its depth (`--full --since 2025-01-01`). A plain `sync` always continues where it stopped.

## MCP tools

| Tool | Returns |
|---|---|
| `today` | Today's snapshot, compared with your 30-day median |
| `day` | The same for any date |
| `sleep` | Sleep stages, score and vitals for a night or a range |
| `trend` | A metric averaged by day, week or month |
| `activities` | Workouts in a date range |
| `activity` | One workout: summary, laps or FIT records |
| `sql` | The result of a read-only `SELECT` |
| `schema` | Tables, columns and units |
| `sync_status` | Archive health and backfill progress |

The database is opened read-only. `sql` accepts a single `SELECT` or `WITH` statement and returns at most 500 rows.

## Configuration

The API key is looked up in this order:

1. `--api-key-file PATH`
2. `GARMIN_PERSONAL_API_KEY`
3. `~/.config/garmin/connect-personal-api-key`

**launchd does not see variables from your shell**, so scheduled syncs need the key in the file.

Data lives in `~/Library/Application Support/garmin-archive-mcp/`. Set `GARMIN_ARCHIVE_DATA_DIR` to move it, and set it before `install-launchd` so that the agent uses the same place.

| File | Contents |
|---|---|
| `garmin.db` | The archive and the tables built from it |
| `fit/` | Original FIT files |
| `token.json` | Cached access token, readable only by you |
| `sync.lock`, `notify-state.json` | Internal state |

The database is not encrypted. The API key and token are kept out of logs, the database and MCP output.

Menstrual cycle endpoints are synced only if you use them: once every 30 days the tool checks the last 90 days for cycle data, with up to four requests.

## Troubleshooting

**The key expired.** Create a new one, replace the contents of the key file, delete `token.json` from the data directory and run `garmin-archive-mcp sync`.

**Scheduled syncs do not run.** Read `~/Library/Logs/garmin-archive-mcp/sync.log`, then `garmin-archive-mcp status`.

**Turn scheduling off.**

```sh
launchctl bootout gui/$(id -u)/com.garmin-archive-mcp.sync
rm ~/Library/LaunchAgents/com.garmin-archive-mcp.sync.plist
```

## Limitations

The [Garmin Personal API](https://developer.garmin.com/gc-developer-program/personal/swagger-docs/) is read-only and covers your own data only. It does not provide Training Readiness, Training Status, race predictions, gear or courses, so they are not in the archive either.

## Development

```sh
go vet ./...
go test ./...
```

Tests need neither a key nor network access. The health data in `testdata/` is invented; `scripts/gen_sample_fit.py` generates the FIT file. Please do not put real Garmin exports in issues or pull requests: they contain health data and location.

## License

[MIT](LICENSE). This is an independent project, not affiliated with or endorsed by Garmin.
