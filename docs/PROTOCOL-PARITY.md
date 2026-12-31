# Protocol parity: moav-client ↔ MoaV server

Which protocols the **MoaV server** hands out, and whether **moav-client** can
actually connect to each, and how. Checked 2026-12-10 against server v2.5.2
(Lantern: v2.6.0-rc.1) and client 1.5.0 plus `[Unreleased]`. The sing-box
mappings below are pinned by `proxy-core/singbox/parity_test.go`; treat that
test as the executable version of this table.

## How the client connects

Three code paths turn a MoaV bundle endpoint into a live tunnel, each exposing a
local SOCKS5 the balancer dials:

1. **sing-box core** (`proxy-core/singbox/generator.go`) — `vless, trojan,
   anytls, ss, hysteria2, vmess, tuic` outbounds, plus `wireguard` via the
   modern `endpoints[]` block. Transports: `tcp, ws, grpc, http/h2, httpupgrade`.
2. **xray core** (`proxy-core/xray/generator.go`) — the endpoints sing-box can't
   speak: `vless` over `xhttp`/`splithttp`/`raw` (Reality or TLS), and the
   bundle's XDNS configs (`vless` over `kcp` + `finalmask` xdns), whose
   outbound is passed through unmodified.
3. **sidecars** (`proxy-core/sidecars/`) — a per-protocol helper container, each
   with its own SOCKS5: MasterDNS `:5300`, Psiphon `:5400`, Tor `:9150`,
   AmneziaWG `:5500`, TrustTunnel `:5600`.

## Parity table

| Server protocol | Client connects? | Via | Notes / gaps |
|---|:---:|---|---|
| Reality (VLESS) | ✅ | sing-box (vless+reality) or xray (reality+xhttp) | full |
| Trojan | ✅ | sing-box `trojan` | full |
| AnyTLS | ✅ | sing-box `anytls` (utls=random) | full |
| Hysteria2 | ✅ | sing-box `hysteria2` (+obfs) | full |
| **Shadowsocks-2022** | ✅ | sing-box `shadowsocks` | 2022-blake3 method strings pass through verbatim (guard-tested) |
| Snell | ❌ | — | Server default since v2.3.0; bundle `snell.txt` holds Surge / Mihomo lines, no share URI, and the importer ignores it. The server speaks Snell v5, and the pinned sing-box 1.14.4 refuses it (`snell: unsupported version: 5`) |
| XHTTP (VLESS+XHTTP+Reality) | ✅ | xray `xhttpSettings` | sing-box deliberately rejects xhttp → routed to xray |
| CDN (VLESS+WS via Cloudflare) | ✅ | sing-box `ws` transport | full |
| WireGuard | ✅ | sing-box `endpoints[]` wireguard | full |
| telemt (Telegram MTProxy) | ❌ | — | parses tg:// / mtproxy:// / t.me/proxy, but neither core has an mtproto outbound (Xray 26.11.9: `unknown config id: mtproto`), so the endpoint is skipped with a log line ([#60](https://github.com/MotherofallVPNs/moav-client/issues/60)) |
| AmneziaWG | ✅ | sidecar `:5500` | needs the user's `awg0.conf` (from bundle); sing-box can't dial AWG. Userspace `amneziawg-go`, so macOS Docker Desktop works too ([SIDECARS.md](SIDECARS.md#amneziawg)) |
| MasterDNS | ✅ | sidecar `:5300` | bundle `masterdns-client_config.toml` (or v1 `masterdns-instructions.txt`) → `writeMasterDNS` |
| TrustTunnel | ✅ | sidecar `:5600` | bundle `trusttunnel.toml` → `writeTrustTunnel` |
| dnstt | ❌ | — | No dnstt client. `sidecars/dns-tunnels/Dockerfile` is the MasterDNS image, built by both the `masterdns` and `dns-tunnels` compose services; `dns-tunnels` has no config volume, so it waits forever for a `client_config.toml`, and nothing listens on the `dns-tunnels:5301` that `sidecars/manager.go` points at. Needs a dnstt-client image and a config generator |
| Slipstream | — | — | Slipstream was removed from MoaV in 2.6.0 because the upstream project is archived. |
| wstunnel (WG-over-wss) | ❌ | — | No client transport. Bundle `*-wgws.conf` is extracted and reported in the import's `result.skipped`. It shares the WireGuard key of `-wg.conf`, so the two can't run at once, and through the client's CONNECT-only SOCKS5 it would lose WireGuard's UDP advantage |
| XDNS (Xray mKCP over DNS) | ✅ | xray, bundle `xdns-config.json` / `xdns-direct-config.json` passed through | **Imported disabled**: on Xray endpoints the prober times only the local CONNECT grant, so XDNS reads a few ms and the latency strategy would send everything through a ~24-60 kbit/s DNS tunnel. Enable it when only DNS gets out ([README](../README.md#xdns-dns-only-fallback)) |
| GooseRelay | ❌ | — | no client path |
| Lantern (v2.6.0-rc.1, opt-in) | ✅ | sidecar `:5700` | bundle `lantern.json` → `writeLantern`; the `lantern` sidecar runs the upstream `getlantern/lantern-box` client, racing SS-2022 / Samizdat / Reflex / Hysteria2X internally via its urltest group. Desktop (docker) only — no upstream mobile build; mobile gets the SS-2022 leg via stock sing-box (issue #59) |

Not client protocols: **Conduit**, **Snowflake** and **MahsaNet** donate the
server's bandwidth or configs to the Psiphon, Tor and Mahsa networks. There is
nothing on the MoaV server for a client to connect to.

Client-only extras (supported by the client, not in the server roster): **VMess**,
**TUIC**, **Psiphon**, plain **Tor**.

## Summary

- **13 of the 17** client-facing protocols in the v2.5.2 roster work
  (counting Lantern's four-protocol group as one).
- **5 gaps**: Snell, wstunnel, telemt, dnstt, GooseRelay.

Follow-up work for the gaps is tracked on the MoaV org project board, not here.

## Version note

`proxy-core/go.mod` is `github.com/MotherofallVPNs/moav-client/proxy-core`,
renamed from the pre-org `ibeezhan` owner.
