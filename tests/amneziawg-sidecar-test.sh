#!/bin/bash
# AmneziaWG sidecar smoke: with awg0 up against an unreachable peer, lookups
# must use the conf's DNS over awg0, not Docker's 127.0.0.11 (forwards from the
# host netns, outside the tunnel). Needs NET_ADMIN + /dev/net/tun.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 1
pass=0; fail=0
ok()  { printf '  ok    %s\n' "$1"; pass=$((pass+1)); }
bad() { printf '  FAIL  %s\n' "$1"; fail=$((fail+1)); }

echo "amneziawg sidecar smoke"

if ! docker info >/dev/null 2>&1; then
  if [ -n "${CI:-}" ]; then echo "FAILED (docker is not available)"; exit 1; fi
  echo "SKIPPED (docker is not available)"; exit 0
fi

pin() { grep -E "^$1=" .env.example | tail -1 | cut -d= -f2-; }
IMG="moav-client-amneziawg-smoke:$$"
NET="awg-smoke-$$"
TMP=$(mktemp -d)
NAMES=()
cleanup() {
  for n in "${NAMES[@]:-}"; do [ -n "$n" ] && docker rm -f "$n" >/dev/null 2>&1; done
  docker network rm "$NET" >/dev/null 2>&1
  docker rmi "$IMG" >/dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

if docker build -q --build-arg "AMNEZIAWG_GO_VERSION=$(pin AMNEZIAWG_GO_VERSION)" \
     --build-arg "AWGTOOLS_VERSION=$(pin AWGTOOLS_VERSION)" -t "$IMG" sidecars/amneziawg >/dev/null; then
  ok "image builds"
else
  bad "image build failed"; echo ""; echo "FAILED ($fail failed, $pass passed)"; exit 1
fi
# A user-defined network, as in compose: that is where 127.0.0.11 is injected.
docker network create "$NET" >/dev/null

# conf <dir> <DNS line or empty>: a throwaway peer on TEST-NET-1 (never answers).
conf() {
  local priv pub
  priv=$(docker run --rm --entrypoint awg "$IMG" genkey)
  pub=$(docker run --rm --entrypoint awg "$IMG" genkey | docker run --rm -i --entrypoint awg "$IMG" pubkey)
  mkdir -p "$1"
  { echo "[Interface]"; echo "PrivateKey = $priv"; echo "Address = 10.99.0.2/32"
    [ -n "$2" ] && echo "$2"
    echo "[Peer]"; echo "PublicKey = $pub"; echo "AllowedIPs = 0.0.0.0/0"
    echo "Endpoint = 192.0.2.1:51820"; } > "$1/awg0.conf"
  chmod -R a+rX "$1"
}
# up <label> <dir>: start the sidecar, wait for microsocks; echoes the name.
up() {
  local n="awg-smoke-$1-$$"
  docker run -d --name "$n" --network "$NET" --cap-add NET_ADMIN --device /dev/net/tun \
    --sysctl net.ipv4.conf.all.src_valid_mark=1 -v "$2:/etc/amneziawg:ro" "$IMG" >/dev/null || return 1
  for _ in $(seq 1 20); do
    docker logs "$n" 2>&1 | grep -q 'SOCKS5 listening' && break
    sleep 1
  done
  echo "$n"
}
nameservers() { docker exec "$1" awk '/^nameserver/{print $2}' /etc/resolv.conf | xargs; }
# every nameserver must route via awg0, so the query is encrypted with the rest
all_via_awg0() {
  local s
  for s in $(nameservers "$1"); do
    docker exec "$1" ip route get "$s" | grep -q ' dev awg0 ' || return 1
  done
}

conf "$TMP/dns" "DNS = 9.9.9.9, 149.112.112.112"
c=$(up dns "$TMP/dns"); NAMES+=("$c")
ns=$(nameservers "$c")
[ "$ns" = "9.9.9.9 149.112.112.112" ] && ok "resolv.conf uses the conf's DNS ($ns)" \
  || bad "resolv.conf nameservers: got '$ns', want '9.9.9.9 149.112.112.112'"
all_via_awg0 "$c" && ok "nameservers route via awg0" || bad "a nameserver routes outside awg0"

conf "$TMP/nodns" ""
c2=$(up nodns "$TMP/nodns"); NAMES+=("$c2")
ns=$(nameservers "$c2")
[ "$ns" = "1.1.1.1" ] && ok "no DNS in conf: falls back to 1.1.1.1 over the tunnel" \
  || bad "no DNS in conf: got '$ns', want '1.1.1.1'"
all_via_awg0 "$c2" && ok "fallback nameserver routes via awg0" || bad "fallback nameserver routes outside awg0"

# awg0 has no IPv6 route, so a v6-only DNS list must still leave something resolvable.
conf "$TMP/dns6" "DNS = 2606:4700:4700::1111"
c3=$(up dns6 "$TMP/dns6"); NAMES+=("$c3")
ns=$(nameservers "$c3")
case " $ns " in *" 1.1.1.1 "*) ok "v6-only DNS: a routable v4 nameserver is added ($ns)" ;;
  *) bad "v6-only DNS: got '$ns', want a v4 nameserver too" ;;
esac

echo ""
if [ "$fail" -gt 0 ]; then
  echo "--- sidecar log ---"; docker logs "$c" 2>&1 | grep '^\[amneziawg\]' | tail -10
  echo "FAILED ($fail failed, $pass passed)"; exit 1
fi
echo "PASSED ($pass checks)"
