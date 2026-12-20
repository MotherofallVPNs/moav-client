#
# Lantern sidecar — runs the upstream lantern-box CLI client.
#
# Pulls the prebuilt Linux binary from github.com/getlantern/lantern-box
# releases (GPL-3.0) and verifies it against the release's published
# per-asset SHA256s. lantern-box is a sing-box superset: it loads the
# bundle's lantern.json (a sing-box config whose outbounds race
# Shadowsocks-2022, Samizdat, Reflex and Hysteria2X through a urltest
# group) and speaks the Lantern-only protocols stock sing-box can't.
#
# Config is mounted at /etc/lantern/lantern.json — written by moav-client on
# startup from sidecars.lantern.config.source_path, with the bundle's
# 127.0.0.1:1080 inbound rewritten to 0.0.0.0:5700 so proxy-core reaches it
# over moav-net (see proxy-core/sidecars/configgen.go writeLantern).
#
# The empty --geo-city-url / --geo-isp-url disable lantern-box's GeoIP
# database downloads (its node-metrics plumbing, not needed as a client) so
# the sidecar never phones lanterngeo.lantern.io. Keep them.
#
FROM debian:bookworm-slim AS fetch
ARG LANTERN_BOX_VERSION=v0.0.275
RUN apt-get update && apt-get install -y --no-install-recommends curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /dl
# SHA256s are the release's per-asset digests (lantern-box_<ver>_checksums.txt);
# a version bump must add its own. The tarball name drops the tag's leading v.
RUN arch="$(uname -m)"; \
    case "$arch" in \
      x86_64)  A=linux_amd64 ;; \
      aarch64) A=linux_arm64 ;; \
      *) echo "unsupported arch $arch (lantern-box ships linux amd64/arm64 only)"; exit 1 ;; \
    esac; \
    case "${LANTERN_BOX_VERSION}/${A}" in \
      v0.0.275/linux_amd64) EXPECTED=983c6df7d772e4d559b234db913e077d8146478144ea8c182a24a7bfa4dfe299 ;; \
      v0.0.275/linux_arm64) EXPECTED=3c730823bd525fedbfe3cf9f61a1d36bc3cc029ab52a6c99a125ee4bf16eb533 ;; \
      *) echo "no pinned SHA256 for lantern-box ${LANTERN_BOX_VERSION} ${A}; add it to sidecars/lantern/Dockerfile" >&2; exit 1 ;; \
    esac; \
    ver="${LANTERN_BOX_VERSION#v}"; \
    curl -fL "https://github.com/getlantern/lantern-box/releases/download/${LANTERN_BOX_VERSION}/lantern-box_${ver}_${A}.tar.gz" -o lb.tar.gz \
    && ACTUAL="$(sha256sum lb.tar.gz | cut -d' ' -f1)" \
    && { [ "$EXPECTED" = "$ACTUAL" ] || { echo "SHA256 mismatch for lantern-box_${ver}_${A}.tar.gz: expected $EXPECTED, got $ACTUAL" >&2; exit 1; }; } \
    && echo "SHA256 OK ($ACTUAL)" \
    && tar xzf lb.tar.gz lantern-box \
    && chmod +x lantern-box \
    # No `version` subcommand upstream; --help proves the binary runs here.
    && ./lantern-box --help >/dev/null

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=fetch /dl/lantern-box /usr/local/bin/lantern-box
VOLUME ["/etc/lantern"]
EXPOSE 5700/tcp
# Wait for lantern.json like the singbox/xray/trusttunnel sidecars: on a cold
# `compose up` this container starts before proxy-core writes it.
ENTRYPOINT ["/bin/sh","-c","\
echo '[lantern] waiting for /etc/lantern/lantern.json (written by moav-client from sidecars.lantern.config.source_path) ...'; \
while [ ! -s /etc/lantern/lantern.json ]; do sleep 1; done; \
echo '[lantern] config detected, starting lantern-box (SOCKS5/HTTP on :5700)'; \
exec /usr/local/bin/lantern-box run --config /etc/lantern/lantern.json --geo-city-url '' --geo-isp-url ''"]
