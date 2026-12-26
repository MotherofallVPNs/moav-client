// Package singbox generates a sing-box config that exposes one local SOCKS5
// inbound per parsed endpoint, with a matching protocol-specific outbound and
// a 1:1 route rule. moav-client then dials each endpoint by SOCKSing to the
// corresponding local sing-box port — keeping the Go balancer in charge of
// strategy selection while delegating real protocol cryptography to sing-box.
package singbox

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"

	"github.com/MotherofallVPNs/moav-client/proxy-core/fieldcheck"
	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

// errUnsupported marks endpoints sing-box can't express at all (xhttp etc.);
// those are expected and not logged. Any other error means the endpoint's
// fields would make sing-box refuse the whole config.
var errUnsupported = errors.New("unsupported by sing-box")

// Config holds the generator inputs.
type Config struct {
	// ListenHost is what we tell sing-box to bind the SOCKS5 inbounds to.
	// Inside Docker this is "0.0.0.0" (so other containers can reach it).
	ListenHost string

	// DialHost is what moav-client should dial to reach sing-box. In Docker
	// this is the service name ("singbox"); on the host it's "127.0.0.1".
	DialHost string

	// BasePort is the first local SOCKS5 port to allocate. Each endpoint
	// gets BasePort+i. Default 10800.
	BasePort int
}

// Defaults returns a sensible default configuration for Docker Compose usage.
func Defaults() Config {
	return Config{
		ListenHost: "0.0.0.0",
		DialHost:   "singbox",
		BasePort:   10800,
	}
}

// Generate builds a sing-box JSON config and returns the updated endpoint
// slice (with Config["socks5_addr"] set to DialHost:port for each endpoint
// that mapped successfully). Endpoints whose protocol cannot be expressed
// as a sing-box outbound are returned unchanged (so the prober still tries
// them via TCP, and the balancer falls back).
func Generate(eps []subscription.Endpoint, cfg Config) (jsonBytes []byte, updated []subscription.Endpoint, err error) {
	if cfg.BasePort == 0 {
		cfg.BasePort = 10800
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
	var endpointsBlock []map[string]any
	var routeRules []map[string]any

	port := cfg.BasePort
	exhausted := 0
	for i := range updated {
		ep := updated[i]
		if ep.Protocol == "sidecar" {
			// Sidecars already expose their own SOCKS5; skip them in sing-box.
			continue
		}

		// WireGuard uses sing-box's newer "endpoints" section, not "outbounds".
		// (AmneziaWG variants stay outside sing-box — they need a dedicated sidecar.)
		var (
			block  map[string]any
			err    error
			outTag string
			isWG   = ep.Protocol == "wireguard"
		)
		tag := fmt.Sprintf("ep-%d", i)
		if isWG {
			block, err = wireguardEndpointBlock(ep)
			outTag = "wg-" + tag
		} else {
			block, err = outboundFromEndpoint(ep)
			outTag = "out-" + tag
		}
		if err != nil {
			if !errors.Is(err, errUnsupported) {
				log.Printf("singbox: dropping %s (%s): %v", tag, ep.ID, err)
			}
			continue
		}
		if port > 65535 {
			exhausted++
			continue
		}
		block["tag"] = outTag
		if isWG {
			endpointsBlock = append(endpointsBlock, block)
		} else {
			outbounds = append(outbounds, block)
		}

		inbounds = append(inbounds, map[string]any{
			"type":        "socks",
			"tag":         "in-" + tag,
			"listen":      cfg.ListenHost,
			"listen_port": port,
		})
		routeRules = append(routeRules, map[string]any{
			"inbound":  []string{"in-" + tag},
			"outbound": outTag,
		})

		updated[i].Config = ensureConfigMap(updated[i].Config)
		updated[i].Config["socks5_addr"] = net.JoinHostPort(cfg.DialHost, strconv.Itoa(port))
		port++
	}
	if exhausted > 0 {
		log.Printf("singbox: port range exhausted after %d endpoints; remaining %d endpoints left unpinned", len(inbounds), exhausted)
	}

	// Always include a "direct" outbound so failed routes fall back somewhere
	// recognisable instead of dropping.
	outbounds = append(outbounds, map[string]any{
		"type": "direct",
		"tag":  "out-direct",
	})

	root := map[string]any{
		"log": map[string]any{
			"level":     "info",
			"timestamp": true,
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": map[string]any{
			"rules":                 routeRules,
			"final":                 "out-direct",
			"auto_detect_interface": false,
		},
	}
	if len(endpointsBlock) > 0 {
		root["endpoints"] = endpointsBlock
	}

	jsonBytes, err = json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("singbox: marshal: %w", err)
	}
	return jsonBytes, updated, nil
}

func ensureConfigMap(m map[string]string) map[string]string {
	if m == nil {
		return make(map[string]string)
	}
	return m
}

// wireguardEndpointBlock builds a sing-box 1.12+ "endpoints[]" entry for a
// WireGuard endpoint. We use the modern endpoint shape rather than the
// deprecated wireguard outbound so the config stays valid going forward.
func wireguardEndpointBlock(ep subscription.Endpoint) (map[string]any, error) {
	host, port, err := fieldcheck.HostPort(ep.Address)
	if err != nil {
		return nil, err
	}
	c := ep.Config
	if c["private_key"] == "" || c["public_key"] == "" {
		return nil, errors.New("wireguard: missing private_key or public_key")
	}
	privKey, err := wgKey("private_key", c["private_key"])
	if err != nil {
		return nil, err
	}
	pubKey, err := wgKey("public_key", c["public_key"])
	if err != nil {
		return nil, err
	}

	addresses := splitNonEmpty(c["address"], ",")
	if len(addresses) == 0 {
		// Sensible default that won't clash with anything else inside the
		// sing-box network namespace.
		addresses = []string{"172.16.0.2/32"}
	}
	allowed := splitNonEmpty(c["allowed_ips"], ",")
	if len(allowed) == 0 {
		allowed = []string{"0.0.0.0/0"}
	}
	mtu := 1408
	if v, err := strconv.Atoi(c["mtu"]); err == nil && v > 0 {
		mtu = v
	}
	peer := map[string]any{
		"address":     host,
		"port":        port,
		"public_key":  pubKey,
		"allowed_ips": allowed,
	}
	if c["psk"] != "" {
		psk, err := wgKey("psk", c["psk"])
		if err != nil {
			return nil, err
		}
		peer["pre_shared_key"] = psk
	}
	ep1 := map[string]any{
		"type":        "wireguard",
		"address":     addresses,
		"private_key": privKey,
		"mtu":         mtu,
		"peers":       []map[string]any{peer},
	}
	return ep1, nil
}

// wgKey re-encodes a 32-byte key in the padded std base64 sing-box decodes.
func wgKey(name, s string) (string, error) {
	b, err := fieldcheck.Key32(s)
	if err != nil {
		return "", fmt.Errorf("wireguard %s: %w", name, err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func splitNonEmpty(s, sep string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// applySpoof rewrites the outbound's server / server_port to point at the
// sni-spoof sidecar when Endpoint.Config["spoof_via"] is set. The TLS
// server_name (the real SNI) is preserved — the spoofer just slips a decoy
// CH onto the wire first. Compatible with VLESS+TLS, Trojan-TLS, VMess-TLS,
// VLESS+WS+TLS — NOT Reality (it has handshake-level crypto that breaks
// when the first CH is faked) or QUIC protocols.
func applySpoof(ob map[string]any, ep subscription.Endpoint) {
	via := ep.Config["spoof_via"]
	if via == "" {
		return
	}
	// Reality is incompatible — the spoofer's fake CH breaks the Reality
	// auth state machine. Skip silently; main.go also filters Reality
	// before generating the spoof mappings, this is just belt-and-braces.
	if ep.Config["security"] == "reality" {
		return
	}
	host, port, err := fieldcheck.HostPort(via)
	if err != nil {
		return
	}
	ob["server"] = host
	ob["server_port"] = port
}

// outboundFromEndpoint maps a parsed subscription endpoint to a sing-box
// outbound block. errUnsupported means sing-box can't express it; any other
// error means a field would make sing-box reject the config.
func outboundFromEndpoint(ep subscription.Endpoint) (map[string]any, error) {
	host, port, err := fieldcheck.HostPort(ep.Address)
	if err != nil {
		return nil, err
	}

	var ob map[string]any
	switch ep.Protocol {
	case "vless":
		ob, err = vlessOutbound(ep, host, port)
	case "trojan":
		ob, err = trojanOutbound(ep, host, port)
	case "anytls":
		ob, err = anytlsOutbound(ep, host, port)
	case "ss":
		ob, err = ssOutbound(ep, host, port)
	case "hysteria2":
		ob, err = hysteria2Outbound(ep, host, port)
	case "vmess":
		ob, err = vmessOutbound(ep, host, port)
	case "tuic":
		ob, err = tuicOutbound(ep, host, port)
	default:
		return nil, errUnsupported
	}
	if err != nil {
		return nil, err
	}
	applySpoof(ob, ep)
	return ob, nil
}

func vlessOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	ob := map[string]any{
		"type":        "vless",
		"server":      host,
		"server_port": port,
		"uuid":        c["uuid"],
	}
	if f := fieldcheck.SingboxFlow(c["flow"]); f != "" {
		ob["flow"] = f
	}

	// TLS / reality.
	security := c["security"]
	if security == "tls" || security == "reality" {
		tls := map[string]any{
			"enabled":     true,
			"server_name": c["sni"],
		}
		if c["alpn"] != "" {
			tls["alpn"] = strings.Split(c["alpn"], ",")
		}
		// Reality refuses to start without uTLS.
		if c["fp"] != "" || security == "reality" {
			tls["utls"] = map[string]any{
				"enabled":     true,
				"fingerprint": normalizeFingerprint(c["fp"]),
			}
		}
		if security == "reality" {
			pbk, err := fieldcheck.RealityPublicKey(c["pbk"])
			if err != nil {
				return nil, err
			}
			if err := fieldcheck.RealityShortID(c["sid"]); err != nil {
				return nil, err
			}
			tls["reality"] = map[string]any{
				"enabled":    true,
				"public_key": pbk,
				"short_id":   c["sid"],
			}
		}
		ob["tls"] = tls
	}

	return withTransport(ob, c)
}

func trojanOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	ob := map[string]any{
		"type":        "trojan",
		"server":      host,
		"server_port": port,
		"password":    c["password"],
	}
	if c["security"] == "tls" || c["security"] == "" {
		tls := map[string]any{
			"enabled":     true,
			"server_name": c["sni"],
		}
		if c["alpn"] != "" {
			tls["alpn"] = strings.Split(c["alpn"], ",")
		}
		if c["fp"] != "" {
			tls["utls"] = map[string]any{
				"enabled":     true,
				"fingerprint": normalizeFingerprint(c["fp"]),
			}
		}
		ob["tls"] = tls
	}
	return withTransport(ob, c)
}

func withTransport(ob map[string]any, c map[string]string) (map[string]any, error) {
	t, err := transportFromConfig(c)
	if err != nil {
		return nil, err
	}
	if t != nil {
		ob["transport"] = t
	}
	return ob, nil
}

// anytlsOutbound maps an AnyTLS endpoint to a sing-box `anytls` outbound.
// AnyTLS is always TLS (it's in the name); we mirror the Trojan TLS block and
// honour the insecure flag. utls fingerprint randomisation is enabled to blend
// the ClientHello with common browsers.
func anytlsOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	tls := map[string]any{
		"enabled":     true,
		"server_name": c["sni"],
		"insecure":    c["insecure"] == "1" || c["insecure"] == "true",
		"utls": map[string]any{
			"enabled":     true,
			"fingerprint": "random",
		},
	}
	if c["alpn"] != "" {
		tls["alpn"] = strings.Split(c["alpn"], ",")
	}
	ob := map[string]any{
		"type":        "anytls",
		"server":      host,
		"server_port": port,
		"password":    c["password"],
		"tls":         tls,
	}
	return ob, nil
}

// ssMethods is sing-box's shadowsocks method set; the value is the 2022 key
// length (0 = any password).
var ssMethods = map[string]int{
	"none": 0, "aes-128-gcm": 0, "aes-192-gcm": 0, "aes-256-gcm": 0,
	"chacha20-ietf-poly1305": 0, "xchacha20-ietf-poly1305": 0,
	"aes-128-ctr": 0, "aes-192-ctr": 0, "aes-256-ctr": 0,
	"aes-128-cfb": 0, "aes-192-cfb": 0, "aes-256-cfb": 0,
	"rc4-md5": 0, "chacha20-ietf": 0, "xchacha20": 0,
	"2022-blake3-aes-128-gcm": 16, "2022-blake3-aes-256-gcm": 32,
	"2022-blake3-chacha20-poly1305": 32,
}

func ssOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	method := strings.ToLower(c["method"])
	keyLen, ok := ssMethods[method]
	if !ok {
		return nil, errors.New("shadowsocks: unknown method")
	}
	if keyLen > 0 {
		// 2022 passwords are base64 keys, ":"-joined for multi-user.
		for _, k := range strings.Split(c["password"], ":") {
			if b, err := base64.StdEncoding.DecodeString(k); err != nil || len(b) != keyLen {
				return nil, fmt.Errorf("shadowsocks: %s password is not a %d-byte base64 key", method, keyLen)
			}
		}
	}
	return map[string]any{
		"type":        "shadowsocks",
		"server":      host,
		"server_port": port,
		"method":      method,
		"password":    c["password"],
	}, nil
}

func hysteria2Outbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	ob := map[string]any{
		"type":        "hysteria2",
		"server":      host,
		"server_port": port,
		"password":    c["auth"],
		"tls": map[string]any{
			"enabled":     true,
			"server_name": c["sni"],
			"insecure":    c["insecure"] == "1" || c["insecure"] == "true",
		},
	}
	if obfs := strings.ToLower(c["obfs"]); obfs != "" && obfs != "none" {
		if obfs != "salamander" {
			return nil, errors.New("hysteria2: unknown obfs type")
		}
		if c["obfs_password"] == "" {
			return nil, errors.New("hysteria2: salamander obfs without password")
		}
		ob["obfs"] = map[string]any{
			"type":     obfs,
			"password": c["obfs_password"],
		}
	}
	// Port hopping: the hysteria2 link carries mport (e.g. "20000-20050"). sing-box
	// server_ports conflicts with server_port, so swap it in and drop the single
	// port; absent/unparseable mport falls back to the single server_port above.
	if sp := hysteria2ServerPorts(c["mport"]); len(sp) > 0 {
		delete(ob, "server_port")
		ob["server_ports"] = sp
	}
	return ob, nil
}

// hysteria2ServerPorts converts a hysteria2 mport value ("20000-20050", a
// single port, or a comma list of either) into sing-box server_ports entries,
// each a colon range "start:end". Invalid parts are skipped; an empty or wholly
// invalid mport yields nil so the caller keeps the single server_port.
func hysteria2ServerPorts(mport string) []string {
	mport = strings.TrimSpace(mport)
	if mport == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(mport, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi := part, part
		if i := strings.IndexByte(part, '-'); i >= 0 {
			lo, hi = strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
		}
		if !validPort(lo) || !validPort(hi) {
			continue
		}
		out = append(out, lo+":"+hi)
	}
	return out
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func vmessOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	ob := map[string]any{
		"type":        "vmess",
		"server":      host,
		"server_port": port,
		"uuid":        c["uuid"],
		"security":    "auto",
	}
	if c["tls"] == "tls" {
		ob["tls"] = map[string]any{
			"enabled":     true,
			"server_name": c["host"],
		}
	}
	return withTransport(ob, c)
}

func tuicOutbound(ep subscription.Endpoint, host string, port int) (map[string]any, error) {
	c := ep.Config
	if !validUUID(c["uuid"]) {
		return nil, errors.New("tuic: uuid is not a UUID")
	}
	ob := map[string]any{
		"type":        "tuic",
		"server":      host,
		"server_port": port,
		"uuid":        c["uuid"],
		"password":    c["password"],
		"tls": map[string]any{
			"enabled":     true,
			"server_name": c["sni"],
		},
	}
	// Unknown values fall back to sing-box's defaults (cubic / native).
	switch cc := strings.ToLower(c["congestion"]); cc {
	case "cubic", "new_reno", "bbr":
		ob["congestion_control"] = cc
	}
	switch m := strings.ToLower(c["udp_relay_mode"]); m {
	case "native", "quic":
		ob["udp_relay_mode"] = m
	}
	return ob, nil
}

// validUUID accepts the canonical 8-4-4-4-12 form and bare 32-hex, which is
// what sing-box's TUIC uuid parser needs.
func validUUID(s string) bool {
	if len(s) == 36 {
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return false
		}
		s = strings.ReplaceAll(s, "-", "")
	}
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// transportFromConfig maps the "net"/"type" transport hint to a sing-box
// transport block. errUnsupported means sing-box can't speak the transport
// (e.g. xhttp is Xray-only); any other error is a path sing-box would refuse.
func transportFromConfig(c map[string]string) (map[string]any, error) {
	net := c["net"]
	if net == "" {
		net = c["type"]
	}
	switch net {
	case "ws", "http", "h2", "httpupgrade":
		if err := fieldcheck.URLPath(c["path"]); err != nil {
			return nil, fmt.Errorf("%s transport: %w", net, err)
		}
	}
	switch net {
	case "", "tcp":
		return nil, nil
	case "ws":
		t := map[string]any{
			"type": "ws",
		}
		if c["path"] != "" {
			t["path"] = c["path"]
		}
		if c["host"] != "" {
			t["headers"] = map[string]any{"Host": c["host"]}
		}
		return t, nil
	case "grpc":
		return map[string]any{
			"type":         "grpc",
			"service_name": c["path"],
		}, nil
	case "http", "h2":
		t := map[string]any{
			"type": "http",
		}
		if c["host"] != "" {
			t["host"] = strings.Split(c["host"], ",")
		}
		if c["path"] != "" {
			t["path"] = c["path"]
		}
		return t, nil
	case "httpupgrade":
		t := map[string]any{
			"type": "httpupgrade",
		}
		if c["path"] != "" {
			t["path"] = c["path"]
		}
		if c["host"] != "" {
			t["host"] = c["host"]
		}
		return t, nil
	default:
		// xhttp, splithttp, raw, etc. — Xray-only or not yet supported.
		return nil, errUnsupported
	}
}

// normalizeFingerprint maps fp onto sing-box's uTLS set; empty, "random"
// and anything unknown become "chrome".
func normalizeFingerprint(fp string) string {
	return fieldcheck.Fingerprint(fp)
}
