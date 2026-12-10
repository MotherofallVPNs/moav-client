package xray

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

func xep(addr string, extra map[string]string) subscription.Endpoint {
	c := map[string]string{"uuid": "11111111-2222-3333-4444-555555555555", "net": "xhttp", "security": "reality", "sni": "s", "pbk": testPBK, "sid": "ab"}
	for k, v := range extra {
		c[k] = v
	}
	return subscription.Endpoint{Protocol: "vless", Address: addr, Config: c}
}

// Issue #60, Xray side: each of these fails `xray run -test` for the whole file.
func xrayRejected() map[string]subscription.Endpoint {
	return map[string]subscription.Endpoint{
		"pbk empty":             xep("1.2.3.4:443", map[string]string{"pbk": ""}),
		"pbk garbage":           xep("1.2.3.4:443", map[string]string{"pbk": "not*base64!"}),
		"sid @fragment":         xep("1.2.3.4:443", map[string]string{"sid": "cfe08c23a85f24@GEMINI_PR"}),
		"sid odd":               xep("1.2.3.4:443", map[string]string{"sid": "abc"}),
		"port 114514":           xep("1.2.3.4:114514", nil),
		"port 65536":            xep("1.2.3.4:65536", nil),
		"missing server":        xep(":443", nil),
		"plaintext to public":   xep("1.2.3.4:443", map[string]string{"security": "none"}),
		"plaintext to domain":   xep("example.com:443", map[string]string{"security": ""}),
		"unknown encryption":    xep("1.2.3.4:443", map[string]string{"encryption": "bogus"}),
		"xdns bad encryption":   xdnsEP("bogus"),
		"xdns plaintext":        xdnsEP("none"),
		"mtproxy (no outbound)": {Protocol: "mtproxy", Address: "1.2.3.4:443", Config: map[string]string{"secret": "ee00"}},
	}
}

func xrayAccepted() map[string]subscription.Endpoint {
	return map[string]subscription.Endpoint{
		"flow vision":           xep("1.2.3.4:443", map[string]string{"flow": "xtls-rprx-vision", "net": "raw"}),
		"flow udp443":           xep("1.2.3.4:443", map[string]string{"flow": "xtls-rprx-vision-udp443", "net": "raw"}),
		"flow udp443x2":         xep("1.2.3.4:443", map[string]string{"flow": "xtls-rprx-vision-udp443-udp443", "net": "raw"}),
		"flow none":             xep("1.2.3.4:443", map[string]string{"flow": "none", "net": "raw"}),
		"fp unsafe":             xep("1.2.3.4:443", map[string]string{"fp": "unsafe"}),
		"fp QQ":                 xep("1.2.3.4:443", map[string]string{"fp": "QQ"}),
		"fp hellochrome_120":    xep("1.2.3.4:443", map[string]string{"fp": "hellochrome_120"}),
		"reality no fp, no sid": xep("1.2.3.4:443", map[string]string{"sid": ""}),
		"tls fp unsafe":         xep("1.2.3.4:443", map[string]string{"security": "tls", "fp": "unsafe"}),
		"xhttp mode bogus":      xep("1.2.3.4:443", map[string]string{"mode": "bogus"}),
		"plaintext to private":  xep("10.0.0.1:443", map[string]string{"security": "none"}),
		"xdns passthrough":      xdnsEP(""),
	}
}

func TestXrayRejectedEndpointsAreDropped(t *testing.T) {
	for name, ep := range xrayRejected() {
		t.Run(name, func(t *testing.T) {
			jsonBytes, updated, err := Generate([]subscription.Endpoint{ep}, Defaults())
			if err != nil {
				t.Fatal(err)
			}
			if updated[0].Config["socks5_addr"] != "" {
				t.Fatalf("endpoint should be dropped, got %q", updated[0].Config["socks5_addr"])
			}
			if jsonBytes != nil {
				t.Fatalf("no config should be written for a lone bad endpoint:\n%s", jsonBytes)
			}
		})
	}
}

func outbound0(t *testing.T, ep subscription.Endpoint) (user, stream map[string]any) {
	t.Helper()
	ob, err := outboundFromEndpoint(ep)
	if err != nil {
		t.Fatalf("should be accepted: %v", err)
	}
	v0 := ob["settings"].(map[string]any)["vnext"].([]any)[0].(map[string]any)
	return v0["users"].([]any)[0].(map[string]any), ob["streamSettings"].(map[string]any)
}

func TestXrayAcceptedEndpointsAreNormalised(t *testing.T) {
	acc := xrayAccepted()
	flows := map[string]string{"flow vision": "xtls-rprx-vision", "flow udp443": "xtls-rprx-vision-udp443", "flow udp443x2": "", "flow none": ""}
	for name, want := range flows {
		user, _ := outbound0(t, acc[name])
		if got, _ := user["flow"].(string); got != want {
			t.Errorf("%s: flow = %q, want %q", name, got, want)
		}
	}
	fps := map[string]string{"fp unsafe": "chrome", "fp QQ": "qq", "fp hellochrome_120": "chrome", "reality no fp, no sid": "chrome"}
	for name, want := range fps {
		_, st := outbound0(t, acc[name])
		if got := st["realitySettings"].(map[string]any)["fingerprint"]; got != want {
			t.Errorf("%s: fingerprint = %v, want %q", name, got, want)
		}
	}
	_, st := outbound0(t, acc["tls fp unsafe"])
	if got := st["tlsSettings"].(map[string]any)["fingerprint"]; got != "chrome" {
		t.Errorf("tls fingerprint = %v, want chrome", got)
	}
	_, st = outbound0(t, acc["xhttp mode bogus"])
	if got := st["xhttpSettings"].(map[string]any)["mode"]; got != "auto" {
		t.Errorf("xhttp mode = %v, want auto", got)
	}
}

func TestXrayPortRangeExhaustion(t *testing.T) {
	eps := []subscription.Endpoint{xep("1.2.3.4:443", nil), xep("1.2.3.4:443", nil), xep("1.2.3.4:443", nil)}
	cfg := Defaults()
	cfg.BasePort = 65535
	jsonBytes, updated, err := Generate(eps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Inbounds []struct {
			Port int `json:"port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Inbounds) != 1 || root.Inbounds[0].Port != 65535 {
		t.Fatalf("want one inbound on 65535, got %+v", root.Inbounds)
	}
	if updated[1].Config["socks5_addr"] != "" || updated[2].Config["socks5_addr"] != "" {
		t.Fatal("overflow endpoints must stay unpinned")
	}
}

// Runs the real binary when xray is on PATH (CI image, or a docker shim).
func TestXrayGeneratedConfigPassesXrayTest(t *testing.T) {
	bin, err := exec.LookPath("xray")
	if err != nil {
		t.Skip("xray not on PATH")
	}
	var eps []subscription.Endpoint
	for _, ep := range xrayAccepted() {
		eps = append(eps, ep)
	}
	for _, ep := range xrayRejected() {
		eps = append(eps, ep)
	}
	jsonBytes, _, err := Generate(eps, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "xray.json")
	if err := os.WriteFile(path, jsonBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "run", "-test", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("xray run -test failed: %v\n%s", err, out)
	}
}
