#!/bin/bash
# Lantern sidecar smoke test: build the image at the pinned lantern-box version
# and check the real client accepts the lantern.json proxy-core generates (the
# golden file in proxy-core/sidecars/testdata/lantern — throwaway fixture
# credentials, unreachable 192.0.2.x servers) and serves SOCKS5 on :5700.
# No server is involved, so this covers build + config + listener only, not
# the tunnel.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 1
pass=0; fail=0
ok()  { printf '  ok    %s\n' "$1"; pass=$((pass+1)); }
bad() { printf '  FAIL  %s\n' "$1"; fail=$((fail+1)); }

echo "lantern sidecar smoke"

if ! docker info >/dev/null 2>&1; then
  # A silent skip would hide a dead test in CI, so only skip on a dev machine.
  if [ -n "${CI:-}" ]; then echo "FAILED (docker is not available)"; exit 1; fi
  echo "SKIPPED (docker is not available)"; exit 0
fi

PIN=$(grep -E '^LANTERN_BOX_VERSION=' .env.example | tail -1 | cut -d= -f2-)
GOLDEN=proxy-core/sidecars/testdata/lantern/lantern.golden.json
IMG="moav-client-lantern-smoke:${PIN}"
TMP=$(mktemp -d)
NAMES=()
cleanup() {
  for n in "${NAMES[@]:-}"; do [ -n "$n" ] && docker rm -f "$n" >/dev/null 2>&1; done
  rm -rf "$TMP"
}
trap cleanup EXIT

# start <label> <config-dir>: run the sidecar with config-dir mounted; echoes the name.
start() {
  local n="lantern-smoke-$1-$$"
  docker run -d --name "$n" -v "$2:/etc/lantern:ro" "$IMG" >/dev/null || return 1
  echo "$n"
}
# socks_greeting <container> <port>: SOCKS5 "no auth" hello, prints the reply as hex.
# The image has no socat/nc; /dev/tcp via bash isn't there either, so exec a
# second python-less probe through docker run on the same network namespace.
socks_greeting() {
  printf '\005\001\000' | docker run --rm -i --network "container:$1" alpine:3.22 \
    sh -c "apk add -q socat >/dev/null 2>&1 && socat -t2 - TCP:127.0.0.1:$2" 2>/dev/null \
    | od -An -tx1 | tr -d ' \n'
}

# --- build -------------------------------------------------------------------
if docker build -q --build-arg "LANTERN_BOX_VERSION=${PIN}" -t "$IMG" sidecars/lantern >/dev/null; then
  ok "image builds at ${PIN} (release SHA256 verified in the fetch stage)"
else
  bad "image build failed at ${PIN}"
  echo ""; echo "FAILED ($fail failed, $pass passed)"; exit 1
fi

# lantern-box has no version subcommand; `check` on the golden config proves
# the pinned binary runs and that our generated config shape parses.
if docker run --rm -v "$(pwd)/proxy-core/sidecars/testdata/lantern:/etc/lantern:ro" \
     --entrypoint /usr/local/bin/lantern-box "$IMG" \
     check --config /etc/lantern/lantern.golden.json >/dev/null 2>&1; then
  ok "lantern-box check accepts the generated config shape"
else
  bad "lantern-box check rejected the golden config"
fi

# --- generated config is accepted, SOCKS5 is served ---------------------------
mkdir -p "$TMP/good" "$TMP/bad" "$TMP/empty"
cp "$GOLDEN" "$TMP/good/lantern.json"
# An unknown outbound type is a hard config error.
sed 's/"type": "shadowsocks"/"type": "no-such-protocol"/' "$GOLDEN" > "$TMP/bad/lantern.json"
chmod -R a+rX "$TMP"

good=$(start good "$TMP/good"); NAMES+=("$good")
reply=""
for _ in $(seq 1 20); do
  reply=$(socks_greeting "$good" 5700)
  [ "$reply" = "0500" ] && break
  sleep 1
done
[ "$reply" = "0500" ] && ok "SOCKS5 answers on :5700" \
  || bad "no SOCKS5 reply on :5700 (got '${reply}')"
logs=$(docker logs "$good" 2>&1)
grep -qi 'decode config\|configuration check failed\|FATAL' <<<"$logs" \
  && bad "client rejected the generated config: $(grep -m3 -i error <<<"$logs")" \
  || ok "generated lantern.json parses"

# --- a bad config is rejected -------------------------------------------------
if docker run --rm -v "$TMP/bad:/etc/lantern:ro" \
     --entrypoint /usr/local/bin/lantern-box "$IMG" \
     check --config /etc/lantern/lantern.json >/dev/null 2>&1; then
  bad "check accepted a config with an unknown outbound type"
else
  ok "a bad config is rejected by lantern-box check"
fi

# --- no config yet → the entrypoint waits, nothing crashes --------------------
idle=$(start idle "$TMP/empty"); NAMES+=("$idle")
sleep 3
if [ "$(docker inspect -f '{{.State.Running}}' "$idle")" = "true" ] \
   && docker logs "$idle" 2>&1 | grep -q 'waiting for /etc/lantern/lantern.json'; then
  ok "idles in the config-wait loop when the bundle has no lantern.json"
else
  bad "idle container not waiting as expected: $(docker logs "$idle" 2>&1 | tail -2)"
fi

echo ""
if [ "$fail" -gt 0 ]; then echo "FAILED ($fail failed, $pass passed)"; exit 1; fi
echo "PASSED ($pass passed)"
