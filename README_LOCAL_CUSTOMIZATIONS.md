# KPTV Proxy Local Customizations

This document tracks all known local divergence from upstream `kpirnie/kptv-proxy`.

## Why this exists

This repo is intentionally customized for this environment. Pulling upstream without reviewing these deltas can break:

- provider grouping behavior
- include/exclude group filters
- stream variant selection for direct Xtream TS URLs
- FFmpeg mode availability
- fallback video behavior

## Updating (Bruce, 2026-12-22)

- This is our own fork (GitHub `brbjr1/kptv-proxy`, public). Never merge, pull or "Sync fork" from the publisher; pushing to
  `upstream` is blocked in this checkout.
- Security updates: `go get` the affected libraries and `go mod tidy` in a `golang:1.26-alpine` container, then
  `docker build --pull -t kptv-proxy:local .`, recreate the container, commit and push to `origin`.
- Last done 2026-12-22: Go 1.26.12, x/crypto 0.62, x/sys 0.51, compress 1.21. Checked first that the running program matched this source.

## Tracked repo-level diffs from upstream

These are code or build changes currently present in the working tree.

### `Dockerfile`

- Added package install: `ffmpeg`
- Why:
  - FFmpeg mode previously failed with `exec: "ffmpeg": executable file not found`.
  - Debian FFmpeg package also provides `ffprobe`, needed by stream analysis paths.

### `work/filter/filter.go`

- Changed filter target from channel-name-only to combined fields:
  - `group-title`
  - `tvg-group`
  - `stream name`
- Group fields are ordered first to support anchored regex patterns (`^`) matching group names.
- Why:
  - Group-based filtering was unreliable when only matching on stream names.

### `work/parser/xtremecodes.go`

- Added `XCCategory` type and `fetchXCCategories(...)`.
- Pulls category names from Xtream endpoints:
  - `get_live_categories`
  - `get_series_categories`
- Updated batch workers to:
  - use category names for `group-title`
  - build regex target as `group + streamName` (group-first)
  - apply include/exclude against that target
- Fallback behavior remains for missing categories (`live`/`series`/`vod` buckets).
- Why:
  - Upstream category metadata was not being preserved as desired for this provider.

### `work/restream/restream.go`

- Added `shouldBypassVariantHandling(streamURL string) bool`.
- In `StreamFromSource`, direct Xtream live TS URLs (`/live/...*.ts`) bypass variant/master handling and stream directly via `streamFromURL`.
- Why:
  - Variant/tracking resolution could redirect to undesirable variants for some channels.

- Never a feed too many (2026-12-26; `work/restream/feeds.go`): `maxConnections` counts per login, so sources on one login share one limit (until 2027-01-01 `Sapphire` and the test source `Sapphire_All`, since removed), and it now also holds in FFmpeg mode (before, it was only checked without FFmpeg). A closed feed counts 4 seconds longer, because the provider frees it late. A new channel waits up to 10 seconds for a free feed, then gets a 503. A channel that is being watched keeps its feed while it reconnects.
  - Why: on 2026-12-25 22:54 and 2026-12-26 04:39 a fourth feed made the provider cut another channel, once in the middle of a recording.
  - Check: `TestFeedLimit` (needs ffmpeg).
- One clock per viewing (2026-12-25; `work/types/streamclock.go`, used in `work/restream/ffmpeg.go`): when the provider drops, the next FFmpeg continues the timestamps of the last one. They start again only for the first client.
- Nothing twice (2026-12-25, same file): on every connection the provider sends the last 20-45 seconds again, with the same timestamps. What was already sent is left out. A recorder that reconnects within 60 seconds (same address and player) continues at the last full picture it got. FFmpeg's info log gives the provider's first timestamp; without it, or if the times don't fit within 120 seconds, nothing is left out. Transcoded sources (antenna) only get the clock.
- A stuck clock (2026-12-25): when the provider starts its clock again, FFmpeg can keep "correcting" it six times a second, and the picture plays with a hole after every sixth of a second until the channel is closed. Twelve corrections within 3 seconds start FFmpeg again on the same client connection (`clockJumps`). The wait before the next such restart doubles from 10 seconds. The last 20-45 seconds may be shown again, because the new clock can't be compared with the old one.
- The loading clip plays once, at normal speed and on the same clock, and then each source is tried again, for as long as clients stay (`playFallbackVideo`). Before, one refused connection meant the clip forever.
- Why:
  - Channels DVR saves the stream as it comes: a restarted clock gave recordings a wrong length and broke seeking.
  - A recording on 2026-12-24 lost its last 21 minutes to the clip after four refusals (403) within 3 seconds.
  - The same recording showed scenes two or three times after reconnects.
- Check: `TestDropsAreSeamless`, `TestReconnectingRecorderContinues` and `TestStuckClockRestarts` (need ffmpeg).

### `work/notify/pushover.go`

- Added Pushover notifier helper for auto-block events.
- Reads runtime env vars:
  - `KPTV_PUSHOVER_ENABLED`
  - `KPTV_PUSHOVER_TOKEN`
  - `KPTV_PUSHOVER_USER_KEY`
- Sends a notification when a stream is auto-blocked with:
  - channel name
  - stream index
  - source name
  - failure count/threshold

### `work/stream/stream.go`

- Added async notification hook after successful `auto_blocked` dead-stream mark.
- Notification trigger currently applies to `auto_blocked` flow (not manual "mark dead" action).

### `work/constants/internal.go`

- Changed `PasswordMinLength` from `12` to `6`.
- Why:
  - Align local admin auth policy with desired operational requirement (minimum 6 characters).

### `work/users/handlers.go`

- Updated change-password validation to use `constants.Internal.PasswordMinLength` instead of hardcoded `8`.
- Why:
  - Ensures registration and password-change flows enforce a single shared minimum length rule.

### `static/register.html`

- Updated registration form password input from `minlength="8"` to `minlength="6"`.
- Updated helper text from `Minimum 8 characters` to `Minimum 6 characters`.
- Why:
  - Keep UI validation/messages aligned with backend auth policy.

### `README_LOCAL_CUSTOMIZATIONS.md`

- Local maintenance runbook (this file).

## Runtime-only customizations (DB/container state)

These are not fully represented by git changes alone.

### DB settings in `/settings/kptv.db`

- FFmpeg global settings:
  - `ffmpegMode`: enabled
  - `ffmpegPreInput`: empty
  - `ffmpegPreOutput`: `-c copy -f mpegts -mpegts_flags +resend_headers -max_interleave_delta 0`
- Sapphire source filtering:
  - include regex keeps US groups/channels
  - exclude regex currently removes:
    - `US - Locals`
    - `US - Music`
    - `Adult` (the login of 2027-01-01 has it; 5 streams, was 3)
- Sapphire HTTP headers:
  - `User-Agent`: `VLC/3.0.18 LibVLC/3.0.18`
  - `Origin`: blank
  - `Referrer`: blank
  - header strategy remains "minimum required", because custom headers can alter upstream behavior

### Auth policy/runtime notes

- Current backend minimum admin password length: `6`.
- Verified runtime behavior:
  - admin password change endpoint accepts new 6-character+ passwords
  - login validated with updated password

### Container environment overrides

- Pushover alerts enabled in container env:
  - `KPTV_PUSHOVER_ENABLED=true`
  - `KPTV_PUSHOVER_TOKEN=...`
  - `KPTV_PUSHOVER_USER_KEY=...`
- Verified by live API test (`status: 1`) from inside the running container.

### Container timezone overrides

- Added container env:
  - `TZ=America/Chicago`
- Added bind mount:
  - `/etc/localtime:/etc/localtime:ro`
- Why:
  - Keep container/UI/log timestamps aligned with host local time (CDT/CST) instead of UTC.

### Container filesystem change

- `/static/loading.ts` replaced in running container with English fallback clip.
- This is not guaranteed to survive image/container recreation unless automated.

## Current image/runtime shape

- Image tag in use: `kptv-proxy:local`
- Container name: `kptv-proxy`
- Port mapping: `8090 -> 8080`
- Persisted volume: `/mnt/cache/appdata/kptv-proxy -> /settings`
- Restart policy: `always`

## Safe upstream update workflow

1. Fetch latest upstream.
2. Create integration branch from current local branch.
3. Merge/rebase upstream.
4. Re-apply/verify all deltas listed above.
5. Rebuild image and recreate container.
6. Run validation checklist before promoting.

## Validation checklist after updates

- `docker exec kptv-proxy which ffmpeg`
- `docker exec kptv-proxy which ffprobe`
- Confirm playlist groups are expected (and excluded groups remain excluded)
- Play at least:
  - `US | CNN`
  - `US | TBS`
- Confirm no unexpected endless fallback loop to `/static/loading.ts`

## Public address (tv.brbjr.com)

- `work/users/middleware.go` `realIP`: believes X-Forwarded-For only from Docker's networks (NPM), and only its last entry, the one NPM adds. The first can be faked, which opened the home-only pages (`/lineup.json`).
- `work/users/handlers.go`: 10 wrong passwords per visitor address, then a wait of up to 15 minutes, on the admin sign-in only. Player logins are not limited.

## One download per channel, and safe disconnects (2026-12-28)

- `work/restream/restream.go`: every streaming loop has a number (`Run`), and an older one ends when a newer one starts. A
  recorder that reconnected during the loading clip left two loops running: both wrote the channel into one stream, so the
  picture jumped back and broke up for 20 minutes, and two provider feeds were used. Test: `runs_test.go`.
- `work/proxy/clientwriter.go`: a client's response is closed before its handler returns. A write after that stopped the whole
  program ("slice bounds out of range" in net/http). Test: `clientwriter_test.go`.

## Two sources on one provider login (2027-01-01)

- The source `Sapphire_Adult` is a copy of `Sapphire` (same login, so they share its 5 streams) with include `(?i)^\s*Adult\b` and no excludes.
- `work/filter/filter.go`, `work/parser/xtremecodes.go`, `work/parser/m3u8.go`: filters and cached lists were kept by address, so
  the second source emptied the first one's list. Filters now go by their patterns, cached lists by source name too. Test: `filter_test.go`.
- `work/handlers/hdhr.go`: `/lineup.json` needs no login, so it leaves out every channel whose source name or any group label contains "adult". Test: `hdhr_test.go`.
- A KPTV account with no allowed sources sees every source, this one too: always fill them in.

## Guide page lists every channel (2027-01-01)

- `work/handlers/guide.go`: `/guide/<user>/<password>` listed only channels found in the program guide (2 of 146 for `Sapphire_Adult`).
  Channels without guide data are now added with "No data". Test: `guide_test.go`.

## Suggested hardening

- Bake desired fallback clip into image build instead of manual container copy.
- Keep this file updated whenever:
  - a `.go`/`Dockerfile` patch is added or removed
  - DB defaults change for production
  - operational assumptions change for provider behavior

