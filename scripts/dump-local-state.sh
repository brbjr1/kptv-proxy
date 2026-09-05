#!/usr/bin/env bash
set -euo pipefail

# Dumps local customization state for kptv-proxy into a timestamped report.
# Usage:
#   scripts/dump-local-state.sh

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${REPO_ROOT}/docs/local-state"
TS="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_FILE="${OUT_DIR}/state-${TS}.md"

mkdir -p "${OUT_DIR}"

{
  echo "# Local State Snapshot"
  echo
  echo "- Generated (UTC): ${TS}"
  echo "- Repo: ${REPO_ROOT}"
  echo
  echo "## Git"
  echo
  echo "### Branch / Status"
  echo
  echo '```'
  git -C "${REPO_ROOT}" rev-parse --abbrev-ref HEAD || true
  git -C "${REPO_ROOT}" status --short || true
  echo '```'
  echo
  echo "### Diff vs Working Tree"
  echo
  echo '```diff'
  git -C "${REPO_ROOT}" diff || true
  echo '```'
  echo
  echo "### Last 10 Commits"
  echo
  echo '```'
  git -C "${REPO_ROOT}" log --oneline -n 10 || true
  echo '```'
  echo
  echo "## Docker / Runtime"
  echo
  echo "### Container Summary (kptv-proxy)"
  echo
  echo '```'
  docker ps --filter name='^kptv-proxy$' --format 'table {{.Names}}\t{{.Image}}\t{{.Status}}\t{{.Ports}}' || true
  echo '```'
  echo
  echo "### Inspect (image, restart, network, mounts, ports)"
  echo
  echo '```'
  docker inspect kptv-proxy --format 'Image={{.Config.Image}}' || true
  docker inspect kptv-proxy --format 'Restart={{.HostConfig.RestartPolicy.Name}}' || true
  docker inspect kptv-proxy --format 'NetworkMode={{.HostConfig.NetworkMode}}' || true
  docker inspect kptv-proxy --format 'PortBindings={{json .HostConfig.PortBindings}}' || true
  docker inspect kptv-proxy --format '{{range .Mounts}}{{println .Source "->" .Destination}}{{end}}' || true
  echo '```'
  echo
  echo "### FFmpeg Availability In Container"
  echo
  echo '```'
  docker exec kptv-proxy sh -lc 'which ffmpeg; which ffprobe; ffmpeg -version | sed -n "1,2p"' || true
  echo '```'
  echo
  echo "## KPTV DB State"
  echo
  echo "### ffmpeg + source filter/header settings"
  echo
  echo '```'
  python3 - <<'PY'
import sqlite3
p='/mnt/cache/appdata/kptv-proxy/kptv.db'
con=sqlite3.connect(p)
cur=con.cursor()
cur.execute("SELECT the_key,the_value FROM kp_settings WHERE the_key IN ('ffmpegMode','ffmpegPreInput','ffmpegPreOutput') ORDER BY the_key")
print("kp_settings:", cur.fetchall())
cur.execute("SELECT name,live_inc_regex,live_exc_regex,user_agent,req_origin,req_referer FROM kp_sources WHERE name='Sapphire'")
print("kp_sources[Sapphire]:", cur.fetchone())
con.close()
PY
  echo '```'
  echo
  echo "### Current Playlist Groups"
  echo
  echo '```'
  python3 - <<'PY'
import urllib.request, re
url='http://127.0.0.1:8090/pl/brbjr/976162'
try:
    text=urllib.request.urlopen(url, timeout=30).read().decode(errors='ignore')
    groups=sorted(set(re.findall(r'group-title=\"([^\"]+)\"', text)))
    for g in groups:
        print(g)
    print(f"TOTAL_GROUPS={len(groups)}")
except Exception as e:
    print("Failed to fetch playlist groups:", e)
PY
  echo '```'
} > "${OUT_FILE}"

echo "Wrote ${OUT_FILE}"
