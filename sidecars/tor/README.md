# Tor Sidecar

Nothing is built here. The `tor` compose service pulls
`peterdavehello/tor-socks-proxy` (C Tor), pinned by digest in
`docker-compose.yml` (`IMAGE_TOR` in `.env` overrides it). The pinned image is
linux/amd64 only, so arm64 hosts need amd64 emulation.

- SOCKS5 on `tor:9150`, the address `proxy-core/sidecars/manager.go` dials when
  `sidecars.tor.enabled: true`.
- Started by `--profile tor` (or `moavc sidecar add tor`).
- No pluggable transports (obfs4, Snowflake) are configured.

See [docs/SIDECARS.md](../../docs/SIDECARS.md#tor).
