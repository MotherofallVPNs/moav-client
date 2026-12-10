// Package xray generates an Xray-core JSON config that exposes one SOCKS5
// inbound per parsed endpoint that sing-box CAN'T speak (xhttp, splithttp,
// other Xray-specific transports). We pair an inbound + outbound + a route
// rule per endpoint exactly like the singbox package, just for the leftover
// protocols. Endpoints already handled by sing-box are skipped here.
//
// Xray and sing-box both run on the moav-net Docker network with their own
// SOCKS5 port ranges — sing-box at base 10800, xray at base 11800 — so the
// balancer just dials whichever socks5_addr the generator pinned on the
// endpoint and doesn't need to know which dialer is on the other side.
package xray

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/MotherofallVPNs/moav-client/proxy-core/fieldcheck"
	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

// Config controls bind / dial hosts and the inbound port range.
type Config struct {
	ListenHost string // 0.0.0.0 inside the xray container
	DialHost   string // "xray" — the docker-compose service name
	BasePort   int    // first inbound port; endpoint i listens on BasePort+i
}

// Defaults returns a sensible Docker-Compose default.
func Defaults() Config {
	return Config{
		ListenHost: "0.0.0.0",
		DialHost:   "xray",
		BasePort:   11800,
	}
}

// HandlesEndpoint reports whether this endpoint should be routed via Xray
// (because sing-box can't speak its transport). The singbox generator already
// rejects xhttp / splithttp / unknown net values; we mirror that decision
// rule here so the two generators never claim the same endpoint.
func HandlesEndpoint(ep subscription.Endpoint) bool {
	if ep.Protocol == "sidecar" {
		return false
	}
	// Neither core has an mtproto outbound (Xray dropped it), so MTProxy
	// endpoints are claimed here only to be skipped with a log line.
	if ep.Protocol == "mtproxy" {
		return true
	}
	c := ep.Config
	net := c["net"]
	if net == "" {
		net = c["type"]
	}
	switch net {
	case "xhttp", "splithttp", "raw", "kcp":
		return true
	}
	return false
}

// Generate builds an Xray config covering only the endpoints HandlesEndpoint
// returns true for. The returned endpoint slice has Config["socks5_addr"]
// pointing at the xray container for those entries; everything else is left
// untouched.
func Generate(eps []subscription.Endpoint, cfg Config) (jsonBytes []byte, updated []subscription.Endpoint, err error) {
	if cfg.BasePort == 0 {
		cfg.BasePort = 11800
	}
	if cfg.ListenHost == "" {
		cfg.ListenHost = "0.0.0.0"
	}
	if cfg.DialHost == "" {
		cfg.DialHost = "127.0.0.1"
	}

	updated = make([]subscription.Endpoint, len(eps))
	copy(updated, eps)

	var inbounds []map[string]any
	var outbounds []map[string]any
	var routeRules []map[string]any

	port := cfg.BasePort
	exhausted := 0
	for i := range updated {
		ep := updated[i]
		if !HandlesEndpoint(ep) {
			continue
		}
		tag := fmt.Sprintf("ep-%d", i)
		ob, err := outboundFromEndpoint(ep)
		if err != nil {
			log.Printf("xray: dropping %s (%s): %v", tag, ep.ID, err)
			continue
		}
		if port > 65535 {
			exhausted++
			continue
		}
		ob["tag"] = "out-" + tag

		inbound := map[string]any{
			"tag":      "in-" + tag,
			"listen":   cfg.ListenHost,
			"port":     port,
			"protocol": "socks",
			"settings": map[string]any{
				"auth": "noauth",
				"udp":  true,
			},
		}
		inbounds = append(inbounds, inbound)
		outbounds = append(outbounds, ob)
		routeRules = append(routeRules, map[string]any{
			"type":        "field",
			"inboundTag":  []string{"in-" + tag},
			"outboundTag": "out-" + tag,
		})

		updated[i].Config = ensureConfigMap(updated[i].Config)
		updated[i].Config["socks5_addr"] = net.JoinHostPort(cfg.DialHost, strconv.Itoa(port))
		port++
	}
	if exhausted > 0 {
		log.Printf("xray: port range exhausted after %d endpoints; remaining %d endpoints left unpinned", len(inbounds), exhausted)
	}

	if len(outbounds) == 0 {
		return nil, updated, nil
	}

	// Add a freedom fallback so unmatched routes go direct rather than dropping.
	outbounds = append(outbounds, map[string]any{
		"tag":      "out-direct",
		"protocol": "freedom",
	})

	root := map[string]any{
		"log":       map[string]any{"loglevel": "warning"},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"routing": map[string]any{
			"domainStrategy": "AsIs",
			"rules":          routeRules,
		},
	}

	jsonBytes, err = json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("xray: marshal: %w", err)
	}
	return jsonBytes, updated, nil
}

func ensureConfigMap(m map[string]string) map[string]string {
	if m == nil {
		return make(map[string]string)
	}
	return m
}

// outboundFromEndpoint maps an endpoint to an Xray outbound. Only VLESS with
// Xray-specific transports is implemented. An error means a field would make
// Xray reject the whole config, so the endpoint must be dropped.
func outboundFromEndpoint(ep subscription.Endpoint) (map[string]any, error) {
	host, port, err := fieldcheck.HostPort(ep.Address)
	if err != nil {
		return nil, err
	}
	if ep.Protocol != "vless" {
		return nil, fmt.Errorf("xray has no %s outbound", ep.Protocol)
	}
	if raw := ep.Config["xray_outbound"]; raw != "" {
		return passthroughOutbound(raw)
	}
	ob, err := vlessOutbound(ep, host, port)
	if err != nil {
		return nil, err
	}
	applySpoof(ob, ep)
	return ob, nil
}

// passthroughOutbound keeps every field of a bundle-supplied outbound as
// given (the caller only replaces "tag"). XDNS lives in
// streamSettings.finalmask, which vlessOutbound cannot express. The #60
// encryption checks still apply, since a refused outbound stops all of Xray.
func passthroughOutbound(raw string) (map[string]any, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil, fmt.Errorf("xray_outbound: %w", err)
	}
	var head struct {
		Settings struct {
			Vnext []struct {
				Address string `json:"address"`
				Users   []struct {
					Encryption string `json:"encryption"`
				} `json:"users"`
			} `json:"vnext"`
		} `json:"settings"`
		StreamSettings struct {
			Security string `json:"security"`
		} `json:"streamSettings"`
	}
	if err := json.Unmarshal([]byte(raw), &head); err != nil {
		return nil, fmt.Errorf("xray_outbound: %w", err)
	}
	if len(head.Settings.Vnext) == 0 {
		return nil, errors.New("xray_outbound: no vnext")
	}
	for _, v := range head.Settings.Vnext {
		for _, u := range v.Users {
			enc := defaultStr(u.Encryption, "none")
			if !encryptionOK(enc) {
				return nil, errors.New("vless: unsupported encryption")
			}
			if enc == "none" && defaultStr(head.StreamSettings.Security, "none") == "none" && !privateAddr(v.Address) {
				return nil, errors.New("vless: no TLS/Reality/encryption to a public address")
			}
		}
	}
	ob := make(map[string]any, len(fields))
	for k, v := range fields {
		ob[k] = v
	}
	return ob, nil
}

func encryptionOK(e string) bool {
	return e == "none" || strings.HasPrefix(e, "mlkem768x25519plus.")
}

// applySpoof rewrites a vless outbound's vnext[0].address/port to the
// sni-spoof sidecar when Endpoint.Config["spoof_via"] is set. Same
// caveats as singbox.applySpoof — Reality is skipped because the
// fake CH breaks Reality auth.
func applySpoof(ob map[string]any, ep subscription.Endpoint) {
	via := ep.Config["spoof_via"]
	if via == "" {
		return
	}
	if ep.Config["security"] == "reality" {
		return
	}
	host, port, err := fieldcheck.HostPort(via)
	if err != nil {
		return
	}
	settings, _ := ob["settings"].(map[string]any)
	if settings == nil {
		return
	}
	if vnext, _ := settings["vnext"].([]any); len(vnext) > 0 {
		if first, _ := vnext[0].(map[string]any); first != nil {
			first["address"] = host
			first["port"] = port
		}
	}
}

func vlessOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	encryption := defaultStr(c["encryption"], "none")
	if !encryptionOK(encryption) {
		return nil, errors.New("vless: unsupported encryption")
	}
	user := map[string]any{
		"id":         c["uuid"],
		"encryption": encryption,
	}
	if f := fieldcheck.XrayFlow(c["flow"]); f != "" {
		user["flow"] = f
	}

	streamSettings := map[string]any{
		"network": defaultStr(c["net"], "tcp"),
	}
	if streamSettings["network"] == "" {
		streamSettings["network"] = c["type"]
	}

	// Reality / TLS.
	switch c["security"] {
	case "reality":
		pbk, err := fieldcheck.RealityPublicKey(c["pbk"])
		if err != nil {
			return nil, err
		}
		if err := fieldcheck.RealityShortID(c["sid"]); err != nil {
			return nil, err
		}
		streamSettings["security"] = "reality"
		streamSettings["realitySettings"] = map[string]any{
			"serverName":  c["sni"],
			"fingerprint": fieldcheck.Fingerprint(c["fp"]),
			"publicKey":   pbk,
			"shortId":     c["sid"],
			"spiderX":     "/",
		}
	case "tls":
		streamSettings["security"] = "tls"
		tlsCfg := map[string]any{
			"serverName":  c["sni"],
			"fingerprint": fieldcheck.Fingerprint(c["fp"]),
		}
		if c["alpn"] != "" {
			tlsCfg["alpn"] = strings.Split(c["alpn"], ",")
		}
		streamSettings["tlsSettings"] = tlsCfg
	default:
		// Xray refuses plaintext VLESS to anything but a private address.
		if encryption == "none" && !privateAddr(host) {
			return nil, errors.New("vless: no TLS/Reality to a public address")
		}
	}

	// Transport-specific settings.
	netKind := streamSettings["network"]
	switch netKind {
	case "xhttp", "splithttp":
		settings := map[string]any{
			"path": defaultStr(c["path"], "/"),
			"host": c["host"],
			"mode": xhttpMode(c["mode"]),
		}
		streamSettings["xhttpSettings"] = settings
	case "ws":
		streamSettings["wsSettings"] = map[string]any{
			"path": defaultStr(c["path"], "/"),
			"headers": map[string]any{
				"Host": c["host"],
			},
		}
	}

	return map[string]any{
		"protocol": "vless",
		"settings": map[string]any{
			"vnext": []any{
				map[string]any{
					"address": host,
					"port":    port,
					"users":   []any{user},
				},
			},
		},
		"streamSettings": streamSettings,
	}, nil
}

// xhttpMode keeps a mode Xray knows and falls back to "auto".
func xhttpMode(m string) string {
	switch m {
	case "auto", "packet-up", "stream-up", "stream-one":
		return m
	}
	return "auto"
}

func privateAddr(host string) bool {
	a, err := netip.ParseAddr(host)
	return err == nil && (a.IsPrivate() || a.IsLoopback())
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
