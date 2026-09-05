# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this repo is

A Go-based IPTV proxy/aggregator (module `kptv-proxy`) that combines multiple IPTV sources into a unified M3U8 playlist and Xtream Codes (XC) compatible API, with a web admin UI, dual streaming modes (native Go restreaming or FFmpeg), stream health monitoring/failover, and SQLite-backed configuration.

This is a **fork of `kpirnie/kptv-proxy`** (`origin` remote points at the upstream repo itself, not a personal fork) that has been **intentionally and heavily customized** for this specific deployment. The local branch has diverged significantly from `origin/main` (dozens of upstream commits behind) and is not meant to be casually rebased/merged with upstream.

**Before touching upstream sync (`git pull`, `git rebase origin/main`, `git merge origin/main`), read `README_LOCAL_CUSTOMIZATIONS.md`.** It's the maintained list of every local deltas from upstream (filter logic, XC category handling, direct Xtream TS URL bypass, Pushover notifications, password policy, Dockerfile ffmpeg package) and why each exists. A naive whole-file "ours" or "theirs" conflict resolution will either break the build (upstream added struct fields/constants that other already-merged files depend on) or silently discard these customizations — the safe approach is a per-file, per-hunk merge that diffs the fork point against the local commit to isolate the *actual* customization before reapplying it on top of upstream.

## Build & Run

There is no local Go toolchain in this dev environment — **build via Docker**:

```bash
# Full production image build (multi-stage: golang:1.27.0-alpine builder -> debian:trixie-slim runtime)
docker build -t kptv-proxy:local .

# Compile-only check (fast feedback, skips the runtime stage)
docker build --target builder -t kptv-proxy-buildcheck .
```

If a Go toolchain ever is available (`go.mod` targets `go 1.26.2`), `go build ./...` / `go vet ./...` from the repo root works directly — there's no build-tag or CGO complexity beyond the SQLite driver (`github.com/ncruces/go-sqlite3`, pure Go, no CGO required).

**There is no automated test suite** (`find . -name "*_test.go"` returns nothing) — verification is via the Docker build compiling and manual runtime checks.

### Admin frontend assets

`static/admin.css` and `static/admin.js` are **generated build artifacts** — never hand-edit them directly. Edit the real sources and rebuild:

```bash
npm install
npm run build          # runs build:css (Tailwind) + build:js (concat work/src/*.js -> terser minify)
# or individually:
npm run build:css      # static/admin-source.css -> static/admin.css (Tailwind, minified)
npm run build:js       # static/src/*.js (concatenated in a fixed order) -> admin-concat.js -> terser -> static/admin.js
```

`build.sh` wraps this with ownership/permission fixups (`chown`, `chmod`) specific to this host's `devtools npm` wrapper — not portable, informational only.

### Local deployment

Runs as a long-lived Docker container on this host, image tag `kptv-proxy:local`, with `/settings` bind-mounted from `/mnt/user/appdata/kptv-proxy` (SQLite config DB, dead-stream state, etc. persist there — see `docker-compose.example.yaml` for the general volume/healthcheck shape, and `README_LOCAL_CUSTOMIZATIONS.md` for this host's actual env vars, port mapping, and container-level overrides like the TZ mount and Pushover credentials).

## Architecture

### Startup flow (`main.go`)

1. `db.Get()` opens/creates the SQLite DB at `constants.Internal.DatabasePath` (`/settings/kptv.db`), `db.MigrateFromJSON()` one-time-migrates a legacy `config.json` if present.
2. `config.LoadConfig()` reads persisted settings (falls back to compiled defaults on first boot).
3. `app.New(cfg)` bootstraps shared dependencies — buffer pool, HTTP client, worker pool (`ants.Pool`), cache — and constructs the central `proxy.StreamProxy`.
4. Background loops start: `RestreamCleanup`, `StartImportRefresh` (periodic source re-import), `StartEPGWarmup`, and the `WatcherManager` (stream health monitoring) if enabled.
5. `proxyInstance.ImportStreams()` does the initial source fetch, then `app.RegisterRoutes` wires up the `gorilla/mux` router and the HTTP server starts.

### Core orchestrator: `work/proxy` (`StreamProxy`)

The `StreamProxy` struct (`work/proxy/stream.go`) is the hub everything else hangs off: config, the concurrent `Channels` map (`xsync.MapOf`), cache, buffer pool, HTTP client, worker pool, per-source rate limiters, the `FilterManager`, and the `WatcherManager`. Source import, channel deduplication/grouping, and playlist generation all live here.

### Streaming engines: `work/restream`

Two mutually exclusive delivery modes, selected by `ffmpegMode` in config:
- **Go restreaming** (`restream.go`, `hls.go`) — single upstream connection fanned out to multiple clients via ring buffers; handles HLS master-playlist/variant detection, segment fetching/pacing, and fallback video looping when all sources fail.
- **FFmpeg mode** (`ffmpeg.go`) — shells out to `ffmpeg`/`ffprobe` for hardware-accelerated transcoding and MPEG-TS discontinuity handling (ad-break recovery); `stats.go` uses `ffprobe` to validate stream quality.

`work/watcher` runs independently of both, polling buffer throughput/activity/context state per active stream and triggering failover via the same restream primitives.

### Ingestion & filtering

- `work/parser` — fetches and parses M3U8 playlists and Xtream Codes API catalogs (live/VOD/series + categories) from configured sources.
- `work/filter` — compiles and applies per-source include/exclude regexes; this fork's `FilterManager` matches against combined `group-title`/`tvg-group`/stream-name (group-first, to support anchored `^` patterns) rather than upstream's stream-name-only matching — see `README_LOCAL_CUSTOMIZATIONS.md`.

### HTTP surface

- `work/app/route.go` registers all routes: public auth routes first, then playlist (`/pl`), stream proxy (`/s`), XC API (`/player_api.php`, `/get.php`, `/xmltv.php`, `/live|movie|series`), EPG/guide, Prometheus `/metrics` (admin-auth gated), the admin UI/API (`work/admin`), and HDHomeRun emulation (`work/handlers/hdhr.go`, RFC1918-restricted).
- `work/handlers` — the actual playlist/stream/XC/HDHR handler implementations.
- `work/admin` — one file per admin resource (channels, config, epgs, logs, sdaccounts, source_groups, stats, streams, system, xcaccounts) mounted under `work/admin/routes.go`.
- `work/users` — session-cookie + Argon2id password auth, API token auth (`token.go`), all gating admin/XC routes via `middleware.go`.

### Config & persistence

- `work/db` — single SQLite connection (`SetMaxOpenConns(1)`, SQLite is single-writer), schema created idempotently in `initSchema`. All admin-editable state (sources, XC/SD accounts, dead streams, EPG mappings) lives here, not in `config.json`.
- `work/config` — `Config` struct + `LoadConfig`/`SaveConfig` layered on top of `work/db`.
- `work/constants/internal.go` — every hardcoded operational tunable (timeouts, buffer sizes, retry counts) lives in one `InternalConstants` struct, each field comment-tagged with the file/function that consumes it. Prefer editing a value here over hunting for a magic number inline.
- `work/types` — shared domain types (`Stream`, `Channel`, `Restreamer`, `RestreamClient`, stats types) used across proxy/restream/watcher/handlers.

### Supporting packages

`work/buffer` (pooled byte buffers), `work/cache` (playlist/EPG cache), `work/client` (HTTP client with per-source header injection), `work/deadstreams`/`work/streamorder` (persisted per-channel dead-stream and manual ordering state), `work/schedulesdirect` (Schedules Direct EPG integration), `work/notify` (this fork's Pushover auto-block alerting), `work/metrics` (Prometheus), `work/logger`.
