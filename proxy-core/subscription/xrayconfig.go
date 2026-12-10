package subscription

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// XDNSProbeTimeout covers the prober's TLS handshake over XDNS at the server's
// default 35-byte MTU: measured 2.3-4.7 s direct and 3.9-14.7 s via public
// resolvers (the first handshake after Xray starts is the slowest).
const XDNSProbeTimeout = 30 * time.Second

// ParseXrayClientConfig turns a full Xray client config (a MoaV bundle's
// xdns-config.json / xdns-direct-config.json) into one Endpoint carrying the
// config's "proxy" outbound verbatim in Config["xray_outbound"]. Only
// VLESS-over-mKCP outbounds are accepted; the xray generator passes the JSON
// through untouched.
func ParseXrayClientConfig(raw []byte, name, rawURI string) (Endpoint, error) {
	var doc struct {
		Outbounds []json.RawMessage `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Endpoint{}, fmt.Errorf("xray config: %w", err)
	}
	for _, ob := range doc.Outbounds {
		var head struct {
			Tag      string `json:"tag"`
			Protocol string `json:"protocol"`
			Settings struct {
				Vnext []struct {
					Address string `json:"address"`
					Port    int    `json:"port"`
				} `json:"vnext"`
			} `json:"settings"`
			StreamSettings struct {
				Network string `json:"network"`
			} `json:"streamSettings"`
		}
		if err := json.Unmarshal(ob, &head); err != nil || head.Tag != "proxy" {
			continue
		}
		if head.Protocol != "vless" || head.StreamSettings.Network != "kcp" || len(head.Settings.Vnext) == 0 {
			return Endpoint{}, fmt.Errorf("xray config: proxy outbound is %s/%s, want vless/kcp",
				head.Protocol, head.StreamSettings.Network)
		}
		v := head.Settings.Vnext[0]
		addr := net.JoinHostPort(v.Address, strconv.Itoa(v.Port))
		return Endpoint{
			ID:       genID("vless", addr),
			Protocol: "vless",
			Name:     name,
			Address:  addr,
			RawURI:   rawURI,
			Config: map[string]string{
				"net":           "kcp",
				"xray_outbound": string(ob),
				"probe_timeout": XDNSProbeTimeout.String(),
			},
			// Off until the user asks for it. The prober times the local SOCKS
			// accept, not the tunnel, so XDNS reports ~1 ms and the default
			// latency strategy would route everything through a ~24-60 kbit/s
			// DNS tunnel. Disabled endpoints are also not probed, which keeps a
			// dead XDNS path from stretching every probe pass.
			Enabled:   false,
			LatencyMs: -1,
			Status:    "unknown",
		}, nil
	}
	return Endpoint{}, errors.New(`xray config: no outbound tagged "proxy"`)
}

// SetXDNSResolvers replaces resolvers[].addrs of every xdns finalmask in an
// outbound. Other fields are kept, though key order and spacing are not.
func SetXDNSResolvers(outbound string, addrs []string) (string, error) {
	var ob map[string]any
	dec := json.NewDecoder(strings.NewReader(outbound))
	dec.UseNumber()
	if err := dec.Decode(&ob); err != nil {
		return "", err
	}
	ss, _ := ob["streamSettings"].(map[string]any)
	fm, _ := ss["finalmask"].(map[string]any)
	masks, _ := fm["udp"].([]any)
	found := false
	for _, m := range masks {
		mask, _ := m.(map[string]any)
		if mask["type"] != "xdns" {
			continue
		}
		settings, _ := mask["settings"].(map[string]any)
		resolvers, _ := settings["resolvers"].([]any)
		for _, r := range resolvers {
			if res, ok := r.(map[string]any); ok {
				res["addrs"] = addrs
				found = true
			}
		}
	}
	if !found {
		return "", errors.New("no xdns resolvers in outbound")
	}
	out, err := json.Marshal(ob)
	return string(out), err
}
