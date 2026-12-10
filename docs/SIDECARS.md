# Sidecars

Optional protocol engines, each a container on the `moav-net` Docker network
exposing a SOCKS5 inbound that moav-client treats as one balancer endpoint.
Pick them in the installer's checklist, add one later with
`moavc sidecar add <name>`, or toggle in the dashboard. Each is gated by a
docker-compose `--profile`, so only chosen images are built.

| Sidecar | Port | Needs |
|---|---|---|
| MasterDNS | 5300 | bundle's `domain` + `key` (DNS tunnel to `m.<bundle>.<tld>`) |
| AmneziaWG | 5500 | a `.conf`; `NET_ADMIN` + `/dev/net/tun` (set in compose) |
| Psiphon | 5400 | nothing — embedded config tunnels out of the box |
| TrustTunnel | 5600 | bundle's `trusttunnel.toml` |
| Tor | 9150 | nothing |

Bundle import (Configs tab, `POST /api/bundles`) wires the config for
MasterDNS, AmneziaWG and TrustTunnel and sets `enabled: true` on each one the
bundle supplies, including one you had switched off; other sidecars are left
as they are. The response lists the sidecars it switched on in
`sidecars_enabled`, starts each one's container, and reports in
`sidecars_missing` any whose image was never built (`moav-client sidecar add
<kind>`). Members the client cannot use yet stay extracted under
`data/<name>/` and are reported in `result.skipped` (`{file, reason}`); today
that is `*-wgws.conf` (WG-over-wstunnel, no client transport yet). Reload to
apply.

## AmneziaWG

microsocks resolves SOCKS5 hostnames inside the container, so the entrypoint
points `/etc/resolv.conf` at the conf's `DNS =` servers (default `1.1.1.1`,
also added when the conf lists only IPv6 servers, since awg0 has no IPv6
route), reached over awg0. Docker's `127.0.0.11` would forward from the host's
network namespace and send the lookup outside the tunnel; verified with tcpdump
against a live AWG server, and `tests/amneziawg-sidecar-test.sh` guards it.

**macOS Docker Desktop works.** `amneziawg-go` is userspace, so it needs only
`/dev/net/tun` and `NET_ADMIN`, both of which the compose entry requests.
Verified on Docker Desktop 4.99.0 (engine 29.9.3), macOS 26: awg0 up, default
route on awg0, and traffic through `:5500` exiting at the server's address.

## TrustTunnel

Runs the upstream prebuilt CLI client
([TrustTunnel/TrustTunnelClient](https://github.com/TrustTunnel/TrustTunnelClient),
Apache-2.0) in SOCKS5 mode. The bundle ships a `[listener.tun]` config; the
sidecar rewrites it to a loopback `[listener.socks]` and `socat`-republishes it
on `0.0.0.0:5600`, so no TUN device or `NET_ADMIN` is needed. The client version
is pinned by `TRUSTTUNNEL_CLIENT_VERSION` in `.env` (currently `v1.3.0`, which
pairs with TrustTunnel endpoint 1.3.1 on the MoaV server).

Everything outside the `[listener.*]` sections of the bundle's `trusttunnel.toml`
reaches the client untouched, so the per-endpoint keys added in client 1.3.0
(`tls_profile`, `client_random_auth_key`) work as soon as a bundle carries them.
`tests/trusttunnel-sidecar-test.sh` builds the image and checks that the pinned
client accepts the generated config and serves SOCKS5 on `:5600`.

## Tor

`peterdavehello/tor-socks-proxy` (linux/amd64 only; arm64 hosts need amd64
emulation), SOCKS5 on `:9150`, no credentials. The container's healthcheck is
overridden with a port-open check (the image's default fetches a Facebook
`.onion`, which is slow/blocked on many networks).

## Psiphon

Psiphon ConsoleClient, built from
[Psiphon-Labs/psiphon-tunnel-core](https://github.com/Psiphon-Labs/psiphon-tunnel-core).
SOCKS5 on `:5400`.

**It tunnels out of the box** — the sidecar ships an embedded config (valid
all-`F` `PropagationChannelId` / `SponsorId` plus the correct remote-server-list
signing key), so it bootstraps a Psiphon circuit with no user input. Supply
your own config only to point at a private Psiphon network:

```yaml
sidecars:
  psiphon:
    enabled: true
    config:
      # Either: a verbatim Psiphon-issued ConsoleClient config:
      config_json: |
        { "PropagationChannelId": "...", "SponsorId": "...",
          "RemoteServerListUrls": [{"URL": "..."}], ... }
      # Or: individual keys merged with safe defaults:
      propagation_channel_id: "<hex>"
      sponsor_id:             "<hex>"
      remote_server_list_signature_public_key: "<base64 RSA pubkey>"
      remote_server_list_url:               "<base64 url>"
      obfuscated_server_list_root_url:      "<base64 url>"
```

Config sources: [psiphon.ca](https://psiphon.ca/en/license.html), or the
`psiphon_config` resource extracted from an official Psiphon Pro build.
