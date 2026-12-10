package xray

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

const xdnsFixture = "../subscription/testdata/xdns-config.json"

func xdnsEP(encryption string) subscription.Endpoint {
	raw, err := os.ReadFile(xdnsFixture)
	if err != nil {
		panic(err)
	}
	if encryption != "" {
		raw = bytes.Replace(raw, []byte("mlkem768x25519plus.native.0rtt."+testPBK), []byte(encryption), 1)
	}
	ep, err := subscription.ParseXrayClientConfig(raw, "XDNS (resolver)", "xdns://"+xdnsFixture)
	if err != nil {
		panic(err)
	}
	return ep
}

func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestXDNSOutboundPassedThrough(t *testing.T) {
	ep := xdnsEP("")
	if !HandlesEndpoint(ep) {
		t.Fatal("xray must claim net=kcp")
	}
	jsonBytes, updated, err := Generate([]subscription.Endpoint{ep}, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].Config["socks5_addr"] != "xray:11800" {
		t.Fatalf("socks5_addr = %q", updated[0].Config["socks5_addr"])
	}
	var root struct {
		Outbounds []map[string]json.RawMessage `json:"outbounds"`
	}
	if err := json.Unmarshal(jsonBytes, &root); err != nil {
		t.Fatal(err)
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal([]byte(ep.Config["xray_outbound"]), &want); err != nil {
		t.Fatal(err)
	}
	got := root.Outbounds[0]
	if compact(t, got["tag"]) != `"out-ep-0"` {
		t.Fatalf("tag = %s", got["tag"])
	}
	if len(got) != len(want) {
		t.Fatalf("keys: got %d, want %d", len(got), len(want))
	}
	for k, w := range want {
		if k == "tag" {
			continue
		}
		if g := compact(t, got[k]); g != compact(t, w) {
			t.Errorf("%s changed:\n got %s\nwant %s", k, g, compact(t, w))
		}
	}
}

func TestXDNSOutboundEncryptionAllowList(t *testing.T) {
	_, updated, err := Generate([]subscription.Endpoint{xdnsEP("bogus")}, Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].Config["socks5_addr"] != "" {
		t.Fatal("unsupported encryption must be dropped")
	}
	if _, err := passthroughOutbound(`{"protocol":"vless"}`); err == nil || !strings.Contains(err.Error(), "vnext") {
		t.Fatalf("missing vnext: err = %v", err)
	}
	if _, err := outboundFromEndpoint(xdnsEP("none")); err == nil {
		t.Fatal("plaintext VLESS to a public address must be dropped (Xray refuses it)")
	}
}
