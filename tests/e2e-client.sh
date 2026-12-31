#!/usr/bin/env bash
# =============================================================================
# moav-client live e2e — brings the client stack up against a REAL MoaV server
# bundle, then proves the tunnel works end to end:
#   1. the bundle's endpoints get parsed,
#   2. moav-client's own /api/probe validates ≥1 endpoint (tunnel + TLS
#      handshake — the same check the dashboard's Probe button runs), and
#   3. a fetch through the aggregate SOCKS5 :1080 exits from the SERVER's IP,
#      not the runner's (proves traffic is actually tunnelled).
#
# It does NOT build a MoaV server — it consumes a bundle/subscription you
# provide (see docs/devdocs/E2E-TESTING.md). Runs on a self-hosted runner via
# .github/workflows/e2e.yml, or by hand:
#
#   MOAV_TEST_SUB_URL=moav://…  MOAV_TEST_EXIT_IP=203.0.113.9  bash tests/e2e-client.sh
#   # or provide a bundle file instead of a URL:
#   MOAV_TEST_BUNDLE=/path/to/bundle.zip  MOAV_TEST_EXIT_IP=…  bash tests/e2e-client.sh
#
# Env:
#   MOAV_TEST_SUB_URL   an http(s) subscription URL, a moav:// URI, or pasted
#                       subscription content (`moav user sub <user>`) (or…)
#   MOAV_TEST_BUNDLE    …a path to a MoaV bundle .zip to import instead
#                       (`moav user base64 <user> | base64 -d > bundle.zip`).
#                       Wins when both are set.
#   MOAV_TEST_EXIT_IP   the server's expected egress IP (the assertion). If
#                       unset, we only assert the fetch is proxied (IP != runner)
#   API                 API base (default http://127.0.0.1:8088)
#   SOCKS               aggregate SOCKS5 (default 127.0.0.1:1080)
#   COMPOSE_UP          command to bring the stack up (default: docker compose up -d --build)
# =============================================================================
set -euo pipefail

API="${API:-http://127.0.0.1:8088}"
SOCKS="${SOCKS:-127.0.0.1:1080}"
EXIT_IP="${MOAV_TEST_EXIT_IP:-}"
ART="${ART_DIR:-.}"; mkdir -p "$ART"
# /api/endpoints carries every credential in the bundle (RawURI, uuid, keys),
# and $ART is uploaded as a CI artifact. Keep the raw copy outside it.
RAW=$(mktemp); trap 'rm -f "$RAW"' EXIT

log()  { printf '\033[0;34m[e2e]\033[0m %s\n' "$*"; }
fail() { printf '\033[0;31m[e2e] FAIL:\033[0m %s\n' "$*" >&2; exit 1; }

# Redact a server IP/domain for logs: keep only first+last char (and the TLD for
# domains), e.g. 203.0.113.9 -> 2…9, sub.example.com -> s…e.com. The raw values
# are still used for the actual assertion — this only affects what's printed, so
# a public CI log doesn't leak the test server's address.
mask() {
  local v="$1"
  case "$v" in ""|"<none>"|unknown|"proxied"*) printf '%s' "$v"; return ;; esac
  if [[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf '%s…%s' "${v:0:1}" "${v: -1}"
  elif [[ "$v" == *.* ]]; then
    local tld="${v##*.}" name="${v%.*}"
    printf '%s…%s.%s' "${name:0:1}" "${name: -1}" "$tld"
  else
    printf '%s…%s' "${v:0:1}" "${v: -1}"
  fi
}

# Mask the host of a host:port / [v6]:port address, keeping the port.
mask_addr() {
  local a="$1" h p
  h="${a%:*}"; p="${a##*:}"; h="${h#[}"; h="${h%]}"
  # a bare single-label host is a compose service (a sidecar), not the server
  if [[ "$h" != *.* && "$h" != *:* ]]; then printf '%s' "$a"; return; fi
  printf '%s:%s' "$(mask "$h")" "$p"
}

# Write the uploadable endpoint summary: protocol, port, status, latency only.
snapshot() {
  jq '{endpoints: [.endpoints[] | {Protocol: (if .Protocol == "sidecar" then .ID else .Protocol end), Port: ((.Address // "") | sub("^.*:"; "")),
        IPv6: ((.Address // "") | startswith("[")), Status, LatencyMs}]}' \
    "$RAW" > "$ART/endpoints.json" 2>/dev/null || true
}

# Scrub server hosts and bundle credentials from text on stdin.
redact() {
  local script; script=$(mktemp)
  {
    jq -r '.endpoints[] | (.Address // "" | sub(":[0-9]+$"; "") | ltrimstr("[") | rtrimstr("]")),
           (.Config // {} | to_entries[]
             | select(.key | test("uuid|pass|key|auth|pbk|sid|path|host|sni")) | .value)' "$RAW" 2>/dev/null
    printf '%s\n' "$EXIT_IP" "${MOAV_TEST_SUB_URL:-}"
  } | awk 'length($0) > 3' | sort -u | while IFS= read -r v; do
    printf 's|%s|<redacted>|g\n' "$(printf '%s' "$v" | sed 's/[][\.*^$|]/\\&/g')"
  done > "$script"
  sed -f "$script"; rm -f "$script"
}

[[ -n "${MOAV_TEST_SUB_URL:-}" || -n "${MOAV_TEST_BUNDLE:-}" ]] \
  || fail "provide MOAV_TEST_SUB_URL or MOAV_TEST_BUNDLE (a server bundle to connect through)"

# --- 1. configure the source -------------------------------------------------
# Start from the example config, then point the subscription at the provided
# bundle/URL. NB: subscription.file wants a *subscription.txt* (a list of URIs),
# NOT a bundle .zip — so we unzip the bundle and reference the files inside.
cp config.yaml.example config.yaml
if [[ -n "${MOAV_TEST_BUNDLE:-}" ]]; then
  [[ -z "${MOAV_TEST_SUB_URL:-}" ]] || log "both MOAV_TEST_BUNDLE and MOAV_TEST_SUB_URL set — using the bundle"
  rm -rf data/e2e-bundle; mkdir -p data/e2e-bundle
  if command -v unzip >/dev/null 2>&1; then
    unzip -o -q "$MOAV_TEST_BUNDLE" -d data/e2e-bundle
  elif command -v python3 >/dev/null 2>&1; then
    python3 -m zipfile -e "$MOAV_TEST_BUNDLE" data/e2e-bundle
  else
    fail "need 'unzip' or python3 on the runner to extract the bundle"
  fi
  # Locate subscription.txt wherever it landed — a bundle may be flat or nested
  # under a top-level dir depending on how it was zipped.
  sub=$(find data/e2e-bundle -type f -name subscription.txt | head -1)
  if [[ -z "$sub" ]]; then
    # Some bundles omit subscription.txt (it's normally written alongside the
    # rendered README). Synthesize it from the share-link files — base64 of the
    # joined V2Ray-compatible URIs, the same format MoaV emits — so a text-only
    # bundle still works.
    uris=$(find data/e2e-bundle -type f -name '*.txt' \
             -exec grep -ahE '^(vless|trojan|ss|hysteria2|anytls|vmess)://' {} + 2>/dev/null | sort -u || true)
    anchor=$(find data/e2e-bundle -type f -name '*.txt' | head -1)
    if [[ -n "$uris" && -n "$anchor" ]]; then
      sub="$(dirname "$anchor")/subscription.txt"
      printf '%s' "$uris" | base64 | tr -d '\n' > "$sub"
      log "no subscription.txt in bundle — synthesized from $(printf '%s\n' "$uris" | grep -c .) share-link(s)"
    else
      echo "extracted files:"; find data/e2e-bundle -type f | sed 's/^/  /' | head -40
      fail "bundle has no subscription.txt and no vless/trojan/ss/… share links to build one"
    fi
  fi
  bdir=$(dirname "$sub")
  # WireGuard / AmneziaWG come as their own .conf files (one endpoint each).
  # v2 bundles name them moav-<server>-wg.conf / -awg.conf; older ones used the
  # bare names. Same suffix match as the importer (proxy-core/bundles).
  wg=""
  for f in "$bdir"/wireguard.conf "$bdir"/*-wg.conf "$bdir"/amneziawg.conf "$bdir"/*-awg.conf; do
    [[ -f "$f" ]] && wg="${wg}\"$f\", "
  done
  log "using bundle: $sub + [${wg%, }]"
  sed -i.bak "s|^  file: \"\".*|  file: \"$sub\"|" config.yaml
  sed -i.bak "s|^  wireguard_files: \[\].*|  wireguard_files: [${wg%, }]|" config.yaml
  # Some protocols are dialable only through their sidecar, never a stock
  # sing-box/xray outbound: enable each when the bundle ships its config
  # (E2E_NO_SIDECARS=1 skips). Profiles accumulate — a bundle may carry both.
  profiles=""
  # sing-box has no AmneziaWG outbound, so that conf is only dialable through
  # its sidecar.
  awg=$(find "$bdir" -maxdepth 1 -type f \( -name amneziawg.conf -o -name '*-awg.conf' \) | head -1)
  if [[ -n "$awg" && -z "${E2E_NO_SIDECARS:-}" ]]; then
    sed -i.bak "/^  amneziawg:/,/source_path:/ { s|enabled: false|enabled: true|; s|source_path: \"\".*|source_path: \"$awg\"|; }" config.yaml
    profiles="${profiles:+$profiles,}amneziawg"
    log "enabling the amneziawg sidecar"
  fi
  # Lantern's Samizdat/Reflex/Hysteria2X legs exist only in lantern-box, so its
  # lantern.json is dialable only through the lantern sidecar. The importer
  # wires the config but leaves the sidecar off (experimental opt-in), so flip
  # it on here when the bundle ships lantern.json.
  lantern=$(find "$bdir" -maxdepth 1 -type f -name lantern.json | head -1)
  if [[ -n "$lantern" && -z "${E2E_NO_SIDECARS:-}" ]]; then
    sed -i.bak "/^  lantern:/,/source_path:/ { s|enabled: false|enabled: true|; s|source_path: \"\".*|source_path: \"$lantern\"|; }" config.yaml
    profiles="${profiles:+$profiles,}lantern"
    log "enabling the lantern sidecar"
  fi
  [[ -n "$profiles" ]] && export COMPOSE_PROFILES="$profiles"
  rm -f config.yaml.bak
elif [[ "$MOAV_TEST_SUB_URL" =~ ^https?:// ]]; then
  log "using subscription URL from MOAV_TEST_SUB_URL"
  esc=$(printf '%s' "$MOAV_TEST_SUB_URL" | sed 's/[&|\\]/\\&/g')
  sed -i.bak "s|^  url: \"\".*|  url: \"${esc}\"|" config.yaml
  rm -f config.yaml.bak
else
  # subscription.url is fetched over HTTP, so a moav:// URI or pasted content
  # (base64 or plain URI list, e.g. `moav user sub`) has to go in as a file.
  log "MOAV_TEST_SUB_URL is not an http(s) URL — importing it as subscription content"
  mkdir -p data/e2e-sub
  printf '%s\n' "$MOAV_TEST_SUB_URL" > data/e2e-sub/subscription.txt
  sed -i.bak 's|^  file: "".*|  file: "data/e2e-sub/subscription.txt"|' config.yaml
  rm -f config.yaml.bak
fi

# Tunnel-only: kill the involuntary direct fallback so a downed/undialable
# endpoint can't make the exit-IP check pass on the runner's own IP. With this,
# a fetch through :1080 either egresses from the server or fails cleanly.
sed -i.bak 's|^  block_direct: false|  block_direct: true|' config.yaml && rm -f config.yaml.bak

# --- 2. bring the stack up ---------------------------------------------------
# docker-compose.yml declares `env_file: .env` (and bind-mounts ./.env), so
# compose refuses to start without it. Seed from the example (values are
# irrelevant for a loopback e2e run).
[[ -f .env ]] || cp .env.example .env 2>/dev/null || touch .env
log "bringing the client stack up…"
${COMPOSE_UP:-docker compose up -d --build}

# Logs are captured here, before the stack goes down: by the time a later
# workflow step runs there are no containers left to read them from.
cleanup() {
  local rc=$?
  if [[ $rc -ne 0 || -n "${E2E_KEEP_LOGS:-}" ]]; then
    docker compose logs --no-color 2>&1 | redact > "$ART/compose-logs.txt" || true
    docker compose ps -a > "$ART/compose-ps.txt" 2>&1 || true
  fi
  log "tearing down…"; docker compose down -v 2>/dev/null || true
  # The extracted bundle is live credentials — don't leave it on the runner.
  rm -rf "$RAW" data/e2e-bundle data/e2e-sub 2>/dev/null || true
}
trap cleanup EXIT

# --- 3. wait for the API + parsed endpoints ---------------------------------
log "waiting for the API…"
for i in $(seq 1 60); do
  curl -fsS "$API/api/healthz" >/dev/null 2>&1 && break
  [[ $i -eq 60 ]] && fail "API never came up on $API"
  sleep 2
done

log "waiting for endpoints to be parsed from the bundle…"
n=0
for i in $(seq 1 30); do
  curl -fsS "$API/api/endpoints" -o "$RAW" 2>/dev/null || true
  n=$(jq '.endpoints | length' "$RAW" 2>/dev/null || echo 0)
  [[ "${n:-0}" -ge 1 ]] && break
  sleep 2
done
[[ "${n:-0}" -ge 1 ]] || fail "no endpoints parsed from the provided bundle"
log "parsed $n endpoint(s):"
snapshot
jq -r '.endpoints[] | "\(if .Protocol == "sidecar" then .ID else .Protocol end)\t\(.Address)"' "$RAW" 2>/dev/null \
  | while IFS=$'\t' read -r proto addr; do printf '  %s\t%s\n' "$proto" "$(mask_addr "$addr")"; done || true

# --- 4. probe (async) then poll endpoints for status ------------------------
# POST /api/probe returns 202 immediately and probes in a goroutine; results
# land as each endpoint's status. Poll until ≥1 is "ok" and every endpoint has
# a verdict, so the per-protocol table below is complete (tunnels take a
# moment; DNS-tunnel protocols are the slowest).
log "triggering probe + waiting for an endpoint to validate…"
oks=0
for i in $(seq 1 40); do
  # Re-trigger every ~15s: a probe that lands before sing-box/xray are
  # listening fails every endpoint within milliseconds.
  (( i % 5 == 1 )) && { curl -fsS -X POST "$API/api/probe" >/dev/null 2>&1 || true; }
  sleep 3
  curl -fsS "$API/api/endpoints" -o "$RAW" 2>/dev/null || true
  oks=$(jq '[.endpoints[] | select(.Status == "ok")] | length' "$RAW" 2>/dev/null || echo 0)
  settled=$(jq '[.endpoints[] | select(.Status != "unknown")] | length' "$RAW" 2>/dev/null || echo 0)
  # Not before the second probe pass has landed (~30s): the first one races
  # xray/sidecar startup and reports "connection refused" for healthy endpoints.
  [[ "${oks:-0}" -ge 1 && "${settled:-0}" -ge "${n:-1}" && $i -ge 10 ]] && break
  # one is ok but stragglers never settled → don't hold the run for them
  [[ "${oks:-0}" -ge 1 && $i -ge 20 ]] && break
  # every endpoint reported a (non-ok) verdict across 3+ probe passes → stop waiting
  [[ "${settled:-0}" -ge "${n:-1}" && $i -ge 15 ]] && break
done
log "probe result: $oks/$n endpoint(s) ok"
snapshot
jq -r '.endpoints[] | "\(if .Protocol == "sidecar" then .ID else .Protocol end)\t\(.Address)\t\(.Status)\t\(.LatencyMs)ms"' "$RAW" 2>/dev/null \
  | while IFS=$'\t' read -r proto addr st ms; do
      printf '  %s\t%s\t%s\t%s\n' "$proto" "$(mask_addr "$addr")" "$st" "$ms"; done || true
[[ "${oks:-0}" -ge 1 ]] || fail "no endpoint validated (0 ok) — server down, bundle stale, or a client-side gap"

# --- 4b. lantern sidecar: when the bundle ships lantern.json, its sidecar
# endpoint must have validated. It's the only path that speaks the server's
# Samizdat/Reflex/Hysteria2X legs, so a passing aggregate :1080 alone wouldn't
# prove lantern-box itself works. Absent (non-lantern bundle) → skip, stay green.
lan_total=$(jq '[.endpoints[] | select(.Protocol=="sidecar" and .Config.sidecar_kind=="lantern")] | length' "$RAW" 2>/dev/null || echo 0)
if [[ "${lan_total:-0}" -ge 1 ]]; then
  lan_ok=$(jq '[.endpoints[] | select(.Protocol=="sidecar" and .Config.sidecar_kind=="lantern" and .Status=="ok")] | length' "$RAW" 2>/dev/null || echo 0)
  log "lantern sidecar: $lan_ok/$lan_total endpoint(s) ok"
  [[ "${lan_ok:-0}" -ge 1 ]] || fail "lantern sidecar endpoint present but did not validate — lantern-box tunnel down (SS-2022/Samizdat/Reflex/Hysteria2X all failed)"
  log "lantern sidecar validated ✓"
else
  log "no lantern sidecar endpoint in this bundle — skipping the lantern assertion"
fi

# --- 5. exit-IP: a fetch through :1080 must egress from the SERVER -----------
log "checking the exit IP through SOCKS5 $SOCKS…"
runner_ip=$(curl -fsS --max-time 15 https://api.ipify.org 2>/dev/null || echo "unknown")
# Retry: the balancer may need a couple of failover attempts, and probing keeps
# settling. block_direct=true means a fetch can't leak out the runner IP — it
# either egresses from the server or fails. Accept on the expected match (or,
# with no expected IP, on any proxied result).
got=""; matched=""
for attempt in $(seq 1 15); do
  for ep in "https://api.ipify.org" "https://ifconfig.me/ip" "https://icanhazip.com"; do
    got=$(curl -fsS --max-time 20 --socks5-hostname "$SOCKS" "$ep" 2>/dev/null | tr -d '[:space:]' || true)
    [[ -n "$got" ]] && break
  done
  if [[ -n "$EXIT_IP" ]]; then
    [[ "$got" == "$EXIT_IP" ]] && { matched=1; break; }
  else
    [[ -n "$got" && "$got" != "$runner_ip" ]] && { matched=1; break; }
  fi
  log "  attempt $attempt: exit=$(mask "${got:-<none>}") (want ${EXIT_IP:+$(mask "$EXIT_IP")}${EXIT_IP:-proxied≠$(mask "$runner_ip")}) — retrying…"
  sleep 5
done
log "runner IP=$(mask "$runner_ip")   tunnel exit IP=$(mask "${got:-<none>}")"
[[ -n "$matched" ]] || {
  if [[ -n "$EXIT_IP" ]]; then fail "tunnel exit IP $(mask "${got:-<none>}") != expected server IP $(mask "$EXIT_IP")"
  else fail "no proxied exit IP through the tunnel (got $(mask "${got:-<none>}"), runner $(mask "$runner_ip"))"; fi
}
log "exit IP confirms tunnelled egress ✓"

log "e2e PASSED"
