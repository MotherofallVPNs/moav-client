package subscription

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestParseXrayClientConfig(t *testing.T) {
	raw, err := os.ReadFile("testdata/xdns-config.json")
	if err != nil {
		t.Fatal(err)
	}
	ep, err := ParseXrayClientConfig(raw, "XDNS (resolver)", "xdns://data/b/xdns-config.json")
	if err != nil {
		t.Fatal(err)
	}
	if ep.Protocol != "vless" || ep.Address != "8.8.8.8:53" || ep.ID != "vless:8.8.8.8:53" ||
		ep.Name != "XDNS (resolver)" || ep.RawURI != "xdns://data/b/xdns-config.json" || !ep.Enabled {
		t.Fatalf("endpoint = %+v", ep)
	}
	if ep.Config["net"] != "kcp" || ep.Config["probe_timeout"] != "30s" {
		t.Fatalf("config = %v", ep.Config)
	}
	var doc struct {
		Outbounds []json.RawMessage `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if ep.Config["xray_outbound"] != string(doc.Outbounds[0]) {
		t.Fatalf("outbound not kept verbatim:\n%s", ep.Config["xray_outbound"])
	}
}

func TestParseXrayClientConfigRejects(t *testing.T) {
	cases := map[string]string{
		"not json":     `{`,
		"no proxy tag": `{"outbounds":[{"tag":"direct","protocol":"freedom"}]}`,
		"not kcp":      `{"outbounds":[{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":"1.2.3.4","port":443}]},"streamSettings":{"network":"tcp"}}]}`,
		"not vless":    `{"outbounds":[{"tag":"proxy","protocol":"vmess","settings":{"vnext":[{"address":"1.2.3.4","port":53}]},"streamSettings":{"network":"kcp"}}]}`,
		"no vnext":     `{"outbounds":[{"tag":"proxy","protocol":"vless","streamSettings":{"network":"kcp"}}]}`,
	}
	for name, raw := range cases {
		if _, err := ParseXrayClientConfig([]byte(raw), "x", "xdns://x"); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestSetXDNSResolvers(t *testing.T) {
	raw, err := os.ReadFile("testdata/xdns-config.json")
	if err != nil {
		t.Fatal(err)
	}
	ep, err := ParseXrayClientConfig(raw, "x", "xdns://x")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.10.34.34:53", "178.22.122.100:53"}
	out, err := SetXDNSResolvers(ep.Config["xray_outbound"], want)
	if err != nil {
		t.Fatal(err)
	}
	var got, orig map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(ep.Config["xray_outbound"]), &orig)
	mask := got["streamSettings"].(map[string]any)["finalmask"].(map[string]any)["udp"].([]any)[0].(map[string]any)
	addrs := mask["settings"].(map[string]any)["resolvers"].([]any)[0].(map[string]any)["addrs"]
	if !reflect.DeepEqual(addrs, []any{want[0], want[1]}) {
		t.Fatalf("addrs = %v", addrs)
	}
	// Everything outside resolvers is untouched.
	mask["settings"].(map[string]any)["resolvers"] = nil
	origMask := orig["streamSettings"].(map[string]any)["finalmask"].(map[string]any)["udp"].([]any)[0].(map[string]any)
	origMask["settings"].(map[string]any)["resolvers"] = nil
	if !reflect.DeepEqual(got, orig) {
		t.Fatalf("other fields changed:\n%s", out)
	}

	if _, err := SetXDNSResolvers(`{"streamSettings":{"network":"kcp"}}`, want); err == nil {
		t.Fatal("want error when the outbound has no xdns resolvers")
	}
}
