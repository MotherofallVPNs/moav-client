package singbox

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

// This file is the client-side protocol parity guard: for every protocol the
// MoaV server can hand out and sing-box is meant to speak, it pins the shape of
// the generated outbound. If a mapping regresses (or the sing-box/xray split
// moves), a case here fails. See docs/PROTOCOL-PARITY.md.

// Valid fixtures: a 32-byte X25519 key (base64url / std) and an SS-2022 PSK.
const (
	testPBK    = "Bjr3tPU92HkYgcTxI0a0EQLeNnk48qvNr_o-Tewlayw"
	testWGKey  = "Bjr3tPU92HkYgcTxI0a0EQLeNnk48qvNr/o+Tewlayw="
	testSS2022 = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	testUUID   = "11111111-2222-3333-4444-555555555555"
)

func mkEP(proto, addr string, cfg map[string]string) subscription.Endpoint {
	return subscription.Endpoint{ID: "t", Protocol: proto, Address: addr, Enabled: true, Status: "ok", Config: cfg}
}

// str fetches ob[key] as a string (t.Fatal on miss/type).
func str(t *testing.T, ob map[string]any, key string) string {
	t.Helper()
	v, ok := ob[key]
	if !ok {
		t.Fatalf("outbound missing key %q; have %v", key, keys(ob))
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("key %q = %v (%T), want string", key, v, v)
	}
	return s
}

func sub(t *testing.T, ob map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := ob[key].(map[string]any)
	if !ok {
		t.Fatalf("key %q not a map: %v", key, ob[key])
	}
	return v
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestOutboundPerProtocol(t *testing.T) {
	cases := []struct {
		name     string
		ep       subscription.Endpoint
		wantType string
		check    func(t *testing.T, ob map[string]any)
	}{
		{
			name:     "reality-vless",
			ep:       mkEP("vless", "1.2.3.4:443", map[string]string{"uuid": "U", "security": "reality", "sni": "www.apple.com", "pbk": testPBK, "sid": "ab", "flow": "xtls-rprx-vision"}),
			wantType: "vless",
			check: func(t *testing.T, ob map[string]any) {
				if str(t, ob, "uuid") != "U" || str(t, ob, "flow") != "xtls-rprx-vision" {
					t.Fatalf("vless uuid/flow wrong: %v", ob)
				}
				reality := sub(t, sub(t, ob, "tls"), "reality")
				if reality["enabled"] != true || str(t, reality, "public_key") != testPBK || str(t, reality, "short_id") != "ab" {
					t.Fatalf("reality block wrong: %v", reality)
				}
			},
		},
		{
			name:     "vless-ws-tls (CDN)",
			ep:       mkEP("vless", "1.2.3.4:443", map[string]string{"uuid": "U", "security": "tls", "sni": "cdn.example.com", "net": "ws", "path": "/ws", "host": "cdn.example.com"}),
			wantType: "vless",
			check: func(t *testing.T, ob map[string]any) {
				tr := sub(t, ob, "transport")
				if str(t, tr, "type") != "ws" || str(t, tr, "path") != "/ws" {
					t.Fatalf("ws transport wrong: %v", tr)
				}
			},
		},
		{
			name:     "trojan",
			ep:       mkEP("trojan", "1.2.3.4:443", map[string]string{"password": "P", "security": "tls", "sni": "s"}),
			wantType: "trojan",
			check: func(t *testing.T, ob map[string]any) {
				if str(t, ob, "password") != "P" {
					t.Fatal("trojan password missing")
				}
				if sub(t, ob, "tls")["enabled"] != true {
					t.Fatal("trojan tls not enabled")
				}
			},
		},
		{
			name:     "anytls",
			ep:       mkEP("anytls", "1.2.3.4:8443", map[string]string{"password": "P", "sni": "s", "insecure": "1"}),
			wantType: "anytls",
			check: func(t *testing.T, ob map[string]any) {
				tls := sub(t, ob, "tls")
				if tls["insecure"] != true {
					t.Fatal("anytls insecure flag not honoured")
				}
				if str(t, sub(t, tls, "utls"), "fingerprint") != "random" {
					t.Fatal("anytls utls fingerprint should be random")
				}
			},
		},
		{
			name:     "shadowsocks-2022",
			ep:       mkEP("ss", "1.2.3.4:8388", map[string]string{"method": "2022-blake3-aes-256-gcm", "password": testSS2022}),
			wantType: "shadowsocks",
			check: func(t *testing.T, ob map[string]any) {
				// SS-2022 method strings must survive verbatim — the whole point
				// of the client speaking Shadowsocks-2022.
				if str(t, ob, "method") != "2022-blake3-aes-256-gcm" {
					t.Fatalf("SS-2022 method mangled: %q", ob["method"])
				}
				if str(t, ob, "password") != testSS2022 {
					t.Fatal("ss password missing")
				}
			},
		},
		{
			name:     "hysteria2",
			ep:       mkEP("hysteria2", "1.2.3.4:443", map[string]string{"auth": "A", "sni": "s", "obfs": "salamander", "obfs_password": "op"}),
			wantType: "hysteria2",
			check: func(t *testing.T, ob map[string]any) {
				if str(t, ob, "password") != "A" { // hy2 auth maps to password
					t.Fatal("hysteria2 auth->password missing")
				}
				obfs := sub(t, ob, "obfs")
				if str(t, obfs, "type") != "salamander" || str(t, obfs, "password") != "op" {
					t.Fatalf("hysteria2 obfs wrong: %v", obfs)
				}
				// No mport -> single server_port, never server_ports.
				if _, ok := ob["server_ports"]; ok {
					t.Fatal("hysteria2 without mport must not emit server_ports")
				}
				if ob["server_port"].(int) != 443 {
					t.Fatalf("hysteria2 server_port = %v, want 443", ob["server_port"])
				}
			},
		},
		{
			name:     "vmess",
			ep:       mkEP("vmess", "1.2.3.4:443", map[string]string{"uuid": "U", "net": "tcp"}),
			wantType: "vmess",
			check: func(t *testing.T, ob map[string]any) {
				if str(t, ob, "security") != "auto" || str(t, ob, "uuid") != "U" {
					t.Fatal("vmess uuid/security wrong")
				}
			},
		},
		{
			name:     "tuic",
			ep:       mkEP("tuic", "1.2.3.4:443", map[string]string{"uuid": testUUID, "password": "P", "congestion": "bbr", "sni": "s"}),
			wantType: "tuic",
			check: func(t *testing.T, ob map[string]any) {
				if str(t, ob, "congestion_control") != "bbr" {
					t.Fatal("tuic congestion_control missing")
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ob, err := outboundFromEndpoint(tc.ep)
			if err != nil {
				t.Fatalf("outboundFromEndpoint(%s): %v", tc.name, err)
			}
			if got := str(t, ob, "type"); got != tc.wantType {
				t.Fatalf("type = %q, want %q", got, tc.wantType)
			}
			if str(t, ob, "server") != "1.2.3.4" {
				t.Fatalf("server host not parsed: %v", ob["server"])
			}
			if tc.check != nil {
				tc.check(t, ob)
			}
		})
	}
}

// Hysteria2 port hopping: an mport range becomes sing-box server_ports (colon
// form), with server_port dropped since the two conflict. Shapes mirror the
// server branch's golden hysteria2 links (tests/singbox-links-test.sh).
func TestHysteria2PortHopping(t *testing.T) {
	base := map[string]string{"auth": "A", "sni": "s", "obfs": "salamander", "obfs_password": "op"}
	withMport := func(m string) subscription.Endpoint {
		c := map[string]string{}
		for k, v := range base {
			c[k] = v
		}
		c["mport"] = m
		return mkEP("hysteria2", "1.2.3.4:443", c)
	}

	cases := []struct {
		name  string
		mport string
		want  []string // nil => expect single server_port, no server_ports
	}{
		{"single range", "20000-20050", []string{"20000:20050"}},
		{"comma list", "443,5000-6000", []string{"443:443", "5000:6000"}},
		{"single port", "20000", []string{"20000:20000"}},
		{"empty falls back", "", nil},
		{"garbage falls back", "notaport", nil},
		{"out of range dropped", "70000-80000", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ob, err := outboundFromEndpoint(withMport(tc.mport))
			if err != nil {
				t.Fatalf("outboundFromEndpoint: %v", err)
			}
			if tc.want == nil {
				if _, ok := ob["server_ports"]; ok {
					t.Fatalf("mport %q should not emit server_ports", tc.mport)
				}
				if ob["server_port"].(int) != 443 {
					t.Fatalf("server_port = %v, want 443", ob["server_port"])
				}
				return
			}
			if _, ok := ob["server_port"]; ok {
				t.Fatal("server_ports is set, so server_port must be dropped (they conflict)")
			}
			got, ok := ob["server_ports"].([]string)
			if !ok {
				t.Fatalf("server_ports type %T, want []string", ob["server_ports"])
			}
			if len(got) != len(tc.want) {
				t.Fatalf("server_ports = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("server_ports[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// xhttp / splithttp / raw / kcp are Xray-only transports — sing-box must REFUSE
// them so the caller routes them through the xray core instead. This pins the split.
func TestXrayOnlyTransportsRejected(t *testing.T) {
	for _, net := range []string{"xhttp", "splithttp", "raw", "kcp"} {
		ep := mkEP("vless", "1.2.3.4:443", map[string]string{"uuid": "U", "security": "reality", "sni": "s", "pbk": testPBK, "net": net})
		if _, err := outboundFromEndpoint(ep); !errors.Is(err, errUnsupported) {
			t.Fatalf("sing-box should reject the Xray-only transport %q", net)
		}
	}
}

// The bundle's XDNS endpoint as subscription.ParseXrayClientConfig builds it.
func TestXDNSEndpointNotClaimed(t *testing.T) {
	raw, err := os.ReadFile("../subscription/testdata/xdns-config.json")
	if err != nil {
		t.Fatal(err)
	}
	ep, err := subscription.ParseXrayClientConfig(raw, "XDNS (resolver)", "xdns://x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outboundFromEndpoint(ep); !errors.Is(err, errUnsupported) {
		t.Fatalf("sing-box must leave XDNS to xray, got %v", err)
	}
	_, updated, err := Generate([]subscription.Endpoint{ep}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].Config["socks5_addr"] != "" {
		t.Fatalf("sing-box pinned XDNS to %q", updated[0].Config["socks5_addr"])
	}
}

func TestOutboundRejectsUnknownAndBadAddr(t *testing.T) {
	if _, err := outboundFromEndpoint(mkEP("nope", "1.2.3.4:443", nil)); !errors.Is(err, errUnsupported) {
		t.Fatalf("unknown protocol should be errUnsupported, got %v", err)
	}
	if _, err := outboundFromEndpoint(mkEP("vless", "not-a-host-port", map[string]string{"uuid": "U"})); err == nil {
		t.Fatal("bad address should be rejected")
	}
}

func TestTransportFromConfig(t *testing.T) {
	supported := map[string]string{"ws": "ws", "grpc": "grpc", "http": "http", "h2": "http", "httpupgrade": "httpupgrade", "": "", "tcp": ""}
	for net, wantType := range supported {
		tr, err := transportFromConfig(map[string]string{"net": net, "path": "/p"})
		if err != nil {
			t.Fatalf("transport %q should be supported: %v", net, err)
		}
		if wantType == "" {
			if tr != nil {
				t.Fatalf("transport %q should map to nil (plain tcp), got %v", net, tr)
			}
			continue
		}
		if tr["type"] != wantType {
			t.Fatalf("transport %q -> %v, want type %q", net, tr, wantType)
		}
	}
	for _, net := range []string{"xhttp", "splithttp", "raw", "bogus"} {
		if _, err := transportFromConfig(map[string]string{"net": net}); !errors.Is(err, errUnsupported) {
			t.Fatalf("transport %q must be unsupported", net)
		}
	}
}

func TestNormalizeFingerprint(t *testing.T) {
	for in, want := range map[string]string{"": "chrome", "random": "chrome", "firefox": "firefox", "safari": "safari"} {
		if got := normalizeFingerprint(in); got != want {
			t.Fatalf("normalizeFingerprint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWireGuardNativeEndpoint(t *testing.T) {
	wg := mkEP("wireguard", "1.2.3.4:51820", map[string]string{
		"private_key": testWGKey, "public_key": testWGKey, "address": "10.0.0.2/32", "allowed_ips": "0.0.0.0/0", "psk": testWGKey,
	})
	jsonBytes, updated, err := Generate([]subscription.Endpoint{wg}, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatalf("Generate emitted invalid JSON: %v", err)
	}
	// WireGuard goes in the modern endpoints[] block, not outbounds.
	eb, ok := root["endpoints"].([]any)
	if !ok || len(eb) != 1 {
		t.Fatalf("expected one wireguard endpoints[] entry, got %v", root["endpoints"])
	}
	e0 := eb[0].(map[string]any)
	if e0["type"] != "wireguard" || e0["private_key"] != testWGKey {
		t.Fatalf("wireguard endpoint block wrong: %v", e0)
	}
	// The endpoint gets a local socks5_addr wired back for the balancer to dial.
	if updated[0].Config["socks5_addr"] == "" {
		t.Fatal("wireguard endpoint should get a socks5_addr assigned")
	}

	// A WG endpoint missing keys is skipped (no endpoints block).
	bad := mkEP("wireguard", "1.2.3.4:51820", map[string]string{"address": "10.0.0.2/32"})
	jb, _, err := Generate([]subscription.Endpoint{bad}, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var root2 map[string]any
	_ = json.Unmarshal(jb, &root2)
	if _, present := root2["endpoints"]; present {
		t.Fatal("keyless wireguard endpoint should be skipped")
	}
}

func TestGenerateShapeAndSidecarSkip(t *testing.T) {
	eps := []subscription.Endpoint{
		mkEP("trojan", "1.2.3.4:443", map[string]string{"password": "P", "security": "tls", "sni": "s"}),
		mkEP("sidecar", "127.0.0.1:5300", map[string]string{}), // must be skipped in sing-box
	}
	jsonBytes, updated, err := Generate(eps, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	outs := root["outbounds"].([]any)
	// exactly one real outbound (trojan) + the always-present direct fallback.
	if len(outs) != 2 {
		t.Fatalf("outbounds = %d, want 2 (trojan + direct)", len(outs))
	}
	last := outs[len(outs)-1].(map[string]any)
	if last["type"] != "direct" || last["tag"] != "out-direct" {
		t.Fatalf("missing direct fallback outbound: %v", last)
	}
	// The trojan endpoint got a socks5_addr; the sidecar did not (skipped).
	if updated[0].Config["socks5_addr"] == "" {
		t.Fatal("trojan endpoint should get socks5_addr")
	}
	if updated[1].Config["socks5_addr"] != "" {
		t.Fatal("sidecar endpoint must be skipped by sing-box (no socks5_addr)")
	}
}

// Issue #60: every shape below made `sing-box check` fail for the whole
// config. Rejected ones must come back unpinned; accepted ones normalised.
func issue60Rejected() map[string]subscription.Endpoint {
	reality := func(pbk, sid string) subscription.Endpoint {
		return mkEP("vless", "1.2.3.4:443", map[string]string{"uuid": testUUID, "security": "reality", "sni": "s", "pbk": pbk, "sid": sid})
	}
	ws := func(net string) subscription.Endpoint {
		return mkEP("vless", "1.2.3.4:443", map[string]string{"uuid": testUUID, "security": "tls", "sni": "s", "net": net, "path": "/a%.."})
	}
	return map[string]subscription.Endpoint{
		"reality pbk empty":      reality("", "ab"),
		"reality pbk short":      reality("c2hvcnQ", "ab"),
		"reality pbk garbage":    reality("not*base64!", "ab"),
		"reality pbk hex":        reality("06daf7b4f53dd8791881c4f12346b41102de367938f2abcdaffa3e4dec256b2c", "ab"),
		"reality sid @fragment":  reality(testPBK, "cfe08c23a85f24@GEMINI_PR"),
		"reality sid odd":        reality(testPBK, "abc"),
		"reality sid too long":   reality(testPBK, "0123456789abcdef01"),
		"port 114514":            mkEP("trojan", "1.2.3.4:114514", map[string]string{"password": "P"}),
		"port 65536":             mkEP("vless", "1.2.3.4:65536", map[string]string{"uuid": testUUID}),
		"port 0":                 mkEP("vless", "1.2.3.4:0", map[string]string{"uuid": testUUID}),
		"missing server":         mkEP("vless", ":443", map[string]string{"uuid": testUUID}),
		"ws path %..":            ws("ws"),
		"httpupgrade path %..":   ws("httpupgrade"),
		"h2 path %..":            ws("h2"),
		"tuic bad uuid":          mkEP("tuic", "1.2.3.4:443", map[string]string{"uuid": "U", "password": "P", "sni": "s"}),
		"ss unknown method":      mkEP("ss", "1.2.3.4:8388", map[string]string{"method": "chacha20", "password": "P"}),
		"ss2022 bad key":         mkEP("ss", "1.2.3.4:8388", map[string]string{"method": "2022-blake3-aes-256-gcm", "password": "short"}),
		"hy2 unknown obfs":       mkEP("hysteria2", "1.2.3.4:443", map[string]string{"auth": "A", "sni": "s", "obfs": "bogus", "obfs_password": "x"}),
		"hy2 salamander no pass": mkEP("hysteria2", "1.2.3.4:443", map[string]string{"auth": "A", "sni": "s", "obfs": "salamander"}),
		"wireguard bad key":      mkEP("wireguard", "1.2.3.4:51820", map[string]string{"private_key": "PRIV", "public_key": testWGKey}),
	}
}

type acceptedCase struct {
	ep    subscription.Endpoint
	check func(t *testing.T, ob map[string]any)
}

func tlsOf(t *testing.T, ob map[string]any) map[string]any { return sub(t, ob, "tls") }

func wantFP(want string) func(t *testing.T, ob map[string]any) {
	return func(t *testing.T, ob map[string]any) {
		t.Helper()
		if got := str(t, sub(t, tlsOf(t, ob), "utls"), "fingerprint"); got != want {
			t.Fatalf("fingerprint = %q, want %q", got, want)
		}
	}
}

func wantFlow(want string) func(t *testing.T, ob map[string]any) {
	return func(t *testing.T, ob map[string]any) {
		t.Helper()
		got, _ := ob["flow"].(string)
		if got != want {
			t.Fatalf("flow = %q, want %q", got, want)
		}
	}
}

func issue60Accepted() map[string]acceptedCase {
	vless := func(extra map[string]string) subscription.Endpoint {
		c := map[string]string{"uuid": testUUID, "security": "tls", "sni": "s"}
		for k, v := range extra {
			c[k] = v
		}
		return mkEP("vless", "1.2.3.4:443", c)
	}
	return map[string]acceptedCase{
		"flow vision kept":       {vless(map[string]string{"flow": "xtls-rprx-vision"}), wantFlow("xtls-rprx-vision")},
		"flow udp443 dropped":    {vless(map[string]string{"flow": "xtls-rprx-vision-udp443"}), wantFlow("")},
		"flow udp443x2 dropped":  {vless(map[string]string{"flow": "xtls-rprx-vision-udp443-udp443"}), wantFlow("")},
		"flow none dropped":      {vless(map[string]string{"flow": "none"}), wantFlow("")},
		"fp unsafe -> chrome":    {vless(map[string]string{"fp": "unsafe"}), wantFP("chrome")},
		"fp qq kept":             {vless(map[string]string{"fp": "qq"}), wantFP("qq")},
		"fp QQ -> qq":            {vless(map[string]string{"fp": "QQ"}), wantFP("qq")},
		"fp hellochrome_120":     {vless(map[string]string{"fp": "hellochrome_120"}), wantFP("chrome")},
		"fp random -> chrome":    {vless(map[string]string{"fp": "random"}), wantFP("chrome")},
		"fp randomized kept":     {vless(map[string]string{"fp": "randomized"}), wantFP("randomized")},
		"trojan fp unsafe":       {mkEP("trojan", "1.2.3.4:443", map[string]string{"password": "P", "sni": "s", "fp": "unsafe"}), wantFP("chrome")},
		"reality without fp":     {vless(map[string]string{"security": "reality", "pbk": testPBK, "sid": ""}), wantFP("chrome")},
		"reality vision firefox": {vless(map[string]string{"security": "reality", "pbk": testPBK, "sid": "0123456789abcdef", "flow": "xtls-rprx-vision", "fp": "firefox"}), wantFP("firefox")},
		"reality padded std pbk": {vless(map[string]string{"security": "reality", "pbk": testWGKey, "sid": "ab"}), func(t *testing.T, ob map[string]any) {
			if got := str(t, sub(t, tlsOf(t, ob), "reality"), "public_key"); got != testPBK {
				t.Fatalf("public_key = %q, want base64url %q", got, testPBK)
			}
		}},
		"ws path ok": {vless(map[string]string{"net": "ws", "path": "/ws%2Fx?ed=2048"}), func(t *testing.T, ob map[string]any) {
			if str(t, sub(t, ob, "transport"), "path") != "/ws%2Fx?ed=2048" {
				t.Fatal("valid ws path must be emitted unchanged")
			}
		}},
		"tuic congestion BBR": {mkEP("tuic", "1.2.3.4:443", map[string]string{"uuid": testUUID, "password": "P", "sni": "s", "congestion": "BBR", "udp_relay_mode": "QUIC"}), func(t *testing.T, ob map[string]any) {
			if str(t, ob, "congestion_control") != "bbr" || str(t, ob, "udp_relay_mode") != "quic" {
				t.Fatalf("tuic not normalised: %v", ob)
			}
		}},
		"tuic bogus options omitted": {mkEP("tuic", "1.2.3.4:443", map[string]string{"uuid": testUUID, "password": "P", "sni": "s", "congestion": "reno", "udp_relay_mode": "xx"}), func(t *testing.T, ob map[string]any) {
			if _, ok := ob["congestion_control"]; ok {
				t.Fatal("unknown congestion_control must be omitted")
			}
			if _, ok := ob["udp_relay_mode"]; ok {
				t.Fatal("unknown udp_relay_mode must be omitted")
			}
		}},
		"ss method upper": {mkEP("ss", "1.2.3.4:8388", map[string]string{"method": "AES-256-GCM", "password": "P"}), func(t *testing.T, ob map[string]any) {
			if str(t, ob, "method") != "aes-256-gcm" {
				t.Fatalf("method = %v", ob["method"])
			}
		}},
		"hy2 obfs none": {mkEP("hysteria2", "1.2.3.4:443", map[string]string{"auth": "A", "sni": "s", "obfs": "none"}), func(t *testing.T, ob map[string]any) {
			if _, ok := ob["obfs"]; ok {
				t.Fatal("obfs=none must emit no obfs block")
			}
		}},
	}
}

func TestIssue60RejectedEndpointsAreDropped(t *testing.T) {
	for name, ep := range issue60Rejected() {
		t.Run(name, func(t *testing.T) {
			jsonBytes, updated, err := Generate([]subscription.Endpoint{ep}, Defaults())
			if err != nil {
				t.Fatal(err)
			}
			if updated[0].Config["socks5_addr"] != "" {
				t.Fatalf("endpoint should be dropped, got socks5_addr %q", updated[0].Config["socks5_addr"])
			}
			var root map[string]any
			if err := json.Unmarshal(jsonBytes, &root); err != nil {
				t.Fatal(err)
			}
			if outs := root["outbounds"].([]any); len(outs) != 1 {
				t.Fatalf("only the direct outbound should remain, got %d", len(outs))
			}
			if _, ok := root["endpoints"]; ok {
				t.Fatal("dropped wireguard must not leave an endpoints block")
			}
		})
	}
}

func TestIssue60AcceptedEndpointsAreNormalised(t *testing.T) {
	for name, tc := range issue60Accepted() {
		t.Run(name, func(t *testing.T) {
			ob, err := outboundFromEndpoint(tc.ep)
			if err != nil {
				t.Fatalf("should be accepted: %v", err)
			}
			tc.check(t, ob)
		})
	}
}

var allowedFP = map[string]bool{"chrome": true, "firefox": true, "safari": true, "edge": true, "ios": true, "android": true, "360": true, "qq": true, "random": true, "randomized": true}

// issue60Config generates one config holding every accepted and rejected
// case, as a real subscription would.
func issue60Config(t *testing.T) ([]byte, []subscription.Endpoint, int) {
	t.Helper()
	var eps []subscription.Endpoint
	for _, tc := range issue60Accepted() {
		eps = append(eps, tc.ep)
	}
	accepted := len(eps)
	for _, ep := range issue60Rejected() {
		eps = append(eps, ep)
	}
	eps = append(eps, mkEP("wireguard", "1.2.3.4:51820", map[string]string{"private_key": testWGKey, "public_key": testWGKey}))
	accepted++
	jsonBytes, updated, err := Generate(eps, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	return jsonBytes, updated, accepted
}

func TestIssue60GeneratedConfigOnlyHasAcceptedValues(t *testing.T) {
	jsonBytes, updated, accepted := issue60Config(t)
	pinned := 0
	for _, ep := range updated {
		if ep.Config["socks5_addr"] != "" {
			pinned++
		}
	}
	if pinned != accepted {
		t.Fatalf("pinned %d endpoints, want %d", pinned, accepted)
	}
	var root struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatal(err)
	}
	for _, ob := range root.Outbounds {
		if f, ok := ob["flow"]; ok && f != "xtls-rprx-vision" {
			t.Errorf("outbound %v has flow %v", ob["tag"], f)
		}
		tls, _ := ob["tls"].(map[string]any)
		if utls, _ := tls["utls"].(map[string]any); utls != nil {
			if fp, _ := utls["fingerprint"].(string); !allowedFP[fp] {
				t.Errorf("outbound %v has fingerprint %q", ob["tag"], fp)
			}
		}
		if r, _ := tls["reality"].(map[string]any); r != nil && utls(tls) == nil {
			t.Errorf("outbound %v has reality without utls", ob["tag"])
		}
	}
}

func utls(tls map[string]any) map[string]any {
	u, _ := tls["utls"].(map[string]any)
	return u
}

// Runs the real binary over the generated config when sing-box is on PATH
// (CI images, or a shim around the pinned docker image).
func TestIssue60GeneratedConfigPassesSingboxCheck(t *testing.T) {
	bin, err := exec.LookPath("sing-box")
	if err != nil {
		t.Skip("sing-box not on PATH")
	}
	jsonBytes, _, _ := issue60Config(t)
	path := filepath.Join(t.TempDir(), "singbox.json")
	if err := os.WriteFile(path, jsonBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "check", "-c", path).CombinedOutput()
	if err != nil {
		t.Fatalf("sing-box check failed: %v\n%s", err, out)
	}
}

func TestPortRangeExhaustion(t *testing.T) {
	var eps []subscription.Endpoint
	for i := 0; i < 5; i++ {
		eps = append(eps, mkEP("trojan", "1.2.3.4:443", map[string]string{"password": "P"}))
	}
	cfg := Defaults()
	cfg.BasePort = 65534
	jsonBytes, updated, err := Generate(eps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Inbounds []struct {
			ListenPort int `json:"listen_port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Inbounds) != 2 {
		t.Fatalf("want 2 inbounds (65534, 65535), got %d", len(root.Inbounds))
	}
	for _, in := range root.Inbounds {
		if in.ListenPort > 65535 {
			t.Fatalf("listen_port %d out of range", in.ListenPort)
		}
	}
	for i, ep := range updated {
		pinned := ep.Config["socks5_addr"] != ""
		if pinned != (i < 2) {
			t.Fatalf("endpoint %d pinned=%v", i, pinned)
		}
	}
}
