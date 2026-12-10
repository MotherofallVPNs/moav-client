# Troubleshooting

Most state is visible in the dashboard: **Endpoints** (health/latency),
**Debug** (logs + per-connection flows), **Diagnostics** (test connectivity
through a chosen endpoint). Start there.

### All endpoints show `error`
- The moav server may be down, or the bundle's credentials/keys are stale.
- Check `moavc logs proxy-core` for `singbox: wrote N-endpoint config`.
  If sing-box isn't generating, ensure `singbox.enabled: true` (it is by
  default) — without it nothing can be dialed.
- A just-imported bundle needs a restart to load: `moavc restart` (the
  Configs tab does this for you).

### One endpoint is missing, or every sing-box / Xray endpoint fails
- `singbox: dropping ep-N (<id>): <reason>` (or `xray: …`): that endpoint
  carries a field the core would refuse, so it is left out and the rest run.
  MTProxy endpoints always log this; Xray has no `mtproto` outbound. Rules:
  [ARCHITECTURE.md](ARCHITECTURE.md#field-validation-and-the-config-check).
- `generated config rejected by singbox check, keeping previous …`: the core
  refused the new file as a whole. It keeps its previous config, proxy-core
  routes nothing through it until the next start, the refused file is at `data/singbox.json.rejected` (or `xray.json.rejected`), and
  the log line ends with the core's error, which points at the outbound. Fix or
  remove that endpoint in its source and restart.

### XDNS endpoints show `DISABLED`
- Expected: they are imported off. Turn one on when only DNS gets out; see
  [README](../README.md#xdns-dns-only-fallback).

### Dashboard / proxy unreachable from another machine
- Ports bind to `127.0.0.1` by default. Use **Settings → Network exposure** →
  `lan` or `public` (re-up to apply), and open the firewall yourself.

### An endpoint probes `ok` but traffic fails (or vice-versa)
- The prober does a real TLS handshake through the tunnel, so a green probe
  means the tunnel carried bytes end-to-end. If a specific destination fails,
  use **Diagnostics** to TCP/DNS-test it *through* that endpoint.

### A `domain` / `domain_suffix` rule isn't matching
- Domain rules match the hostname the client sends. A client that resolves
  names itself sends only an IP: use `socks5h://` (remote DNS), not
  `socks5://`. HTTP CONNECT clients send the hostname already.
- Rules are first-match-wins, so an earlier `port` or `protocol` rule can
  take the connection before the domain rule is reached.
- A trailing dot (`example.com.`) is ignored when matching, so it is not the
  cause.
- See [PLUGINS.md](PLUGINS.md#what-the-rules-see) for what each client sends.

### A `geoip:` rule isn't blocking/matching
- A hostname is tested against geoip only if no `domain*`, `port` or
  `protocol` rule matched it first (name rules win), and only via proxy-core's
  local DNS answer. If that lookup fails, the log shows
  `route: local lookup of <name> … failed` and the connection takes the
  default proxy route. `.ir` names are still kept direct in that case by the
  shipped `domain_suffix: ir → direct` rule, which needs no lookup (see
  [PLUGINS.md](PLUGINS.md#why-ir-names-also-have-a-name-rule)).
- If `geoip/<cc>.txt` is missing, the rule is inert and proxy-core logs a
  one-time `WARN … rules matching geoip:<cc> are INERT`. Generate the list:
  `scripts/update-geoip.sh <cc>`.

### `block_direct` and direct rules
- The kill-switch only drops the *involuntary* fallback (when every endpoint is
  down). Explicit `direct` rules (e.g. `lan-direct`, `geoip:ir → direct`) are
  always honored — LAN/Iran-direct still work with it on. For a strict
  no-direct policy, also disable those rules. The dashboard toggle lists any
  active `direct` rules when the kill-switch is on.

### A sidecar container is up but not tunneling
- Sidecars need their config: MasterDNS (`domain`+`key`), AmneziaWG/TrustTunnel
  (`source_path`). Importing a bundle wires these automatically; check the
  `sidecars.<kind>.config` block in `config.yaml`.
- Psiphon tunnels out of the box; Tor may take a minute to bootstrap a circuit.
- AmneziaWG on macOS Docker Desktop: the handshake completes but no traffic
  flows. It needs a Linux host ([SIDECARS.md](SIDECARS.md#amneziawg)).
- See [SIDECARS.md](SIDECARS.md).

### Tor shows `unhealthy`
- Expected only briefly during bootstrap. The healthcheck is a SOCKS port
  check; the dashboard probe validates real egress.

### Can't switch branches / `git` shows only one commit
- The installer makes a **shallow, single-branch clone** (`--depth=1 --branch
  main`), so `git branch -a` shows only `main` and `git checkout dev` just
  copies it. Use the wrapper, which fetches the branch's tip explicitly:
  ```bash
  moavc update -b dev      # or any branch
  ```
- To recover by hand:
  ```bash
  cd ~/moav-client
  git fetch --depth=1 origin dev
  git checkout -B dev FETCH_HEAD
  moavc restart
  ```

### Reset / remove everything
```bash
moavc uninstall          # stop + remove containers (config + data kept)
moavc uninstall --wipe   # also delete config.yaml, .env, data/, volumes & images
```
To stop without removing: `moavc down` (add `--profile all-sidecars -v`
on a raw `docker compose down` to also drop sidecar volumes).
