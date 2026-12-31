package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MotherofallVPNs/moav-client/proxy-core/balancer"
	"github.com/MotherofallVPNs/moav-client/proxy-core/plugins"
	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

// newTestMux builds a Server + mux exactly like ListenAndServe but doesn't
// open a TCP listener, so tests run in-process.
func newTestMux(t *testing.T, cfgPath, statePath string, endpoints []subscription.Endpoint) (*Server, http.Handler) {
	t.Helper()
	b := balancer.New(balancer.StrategyLatency)
	b.SetEndpoints(endpoints)
	eng := plugins.NewEngine(nil)

	s := New(0, cfgPath, statePath, b, eng)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/endpoints", s.handleEndpoints)
	mux.HandleFunc("/api/endpoints/", s.handleEndpointPatch)
	mux.HandleFunc("/api/healthz", s.handleHealth)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/stats", s.handleStats)
	mux.HandleFunc("/api/strategy", s.handleStrategy)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/plugins", s.handlePlugins)
	mux.HandleFunc("/api/sources", s.handleSources)
	mux.HandleFunc("/api/sources/", s.handleSourceByName)
	mux.HandleFunc("/api/exposure", s.handleExposure)
	return s, withCORS(withBasicAuth(mux))
}

func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEndpointPatch_RoundTrips(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	statePath := filepath.Join(dir, "state.json")
	mustWriteFile(t, cfgPath, "proxy: {socks5_port: 1080}\n")

	endpoints := []subscription.Endpoint{
		{ID: "vless:1.2.3.4:443", Protocol: "vless", Address: "1.2.3.4:443", Enabled: true, Priority: 5},
	}
	s, mux := newTestMux(t, cfgPath, statePath, endpoints)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// PATCH: flip enabled to false, priority to 1.
	body := bytes.NewBufferString(`{"enabled": false, "priority": 1}`)
	req, _ := http.NewRequest("PATCH", ts.URL+"/api/endpoints/vless:1.2.3.4:443", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("PATCH status %d: %s", resp.StatusCode, raw)
	}

	// Balancer should reflect the change.
	got := s.balancer.Endpoints()[0]
	if got.Enabled || got.Priority != 1 {
		t.Errorf("balancer not patched: %+v", got)
	}
	// state.json should exist with the new values.
	if _, err := os.Stat(statePath); err != nil {
		t.Errorf("state.json not written after patch: %v", err)
	}
}

// TestUnsupportedEndpointSurfacedTruthfully asserts an endpoint with no dial
// path (status "unsupported") is returned verbatim by /api/endpoints and is
// NOT tallied as healthy by /api/sources — so the dashboard shows it honestly
// rather than as a live upstream.
func TestUnsupportedEndpointSurfacedTruthfully(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustWriteFile(t, cfgPath, "subscription:\n  url: https://sub.example/x\n")

	endpoints := []subscription.Endpoint{
		{ID: "vless:1.1.1.1:443", Protocol: "vless", Address: "1.1.1.1:443", Source: "default", Enabled: true, Status: "ok", LatencyMs: 20},
		{ID: "mtproxy:2.2.2.2:443", Protocol: "mtproxy", Address: "2.2.2.2:443", Source: "default", Enabled: true, Status: "unsupported", LatencyMs: -1},
	}
	_, mux := newTestMux(t, cfgPath, filepath.Join(dir, "state.json"), endpoints)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// /api/endpoints returns the status verbatim.
	resp, err := http.Get(ts.URL + "/api/endpoints")
	if err != nil {
		t.Fatal(err)
	}
	var epResp struct {
		Endpoints []subscription.Endpoint `json:"endpoints"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&epResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var mtStatus string
	for _, e := range epResp.Endpoints {
		if e.Protocol == "mtproxy" {
			mtStatus = e.Status
		}
	}
	if mtStatus != "unsupported" {
		t.Fatalf("/api/endpoints mtproxy status = %q, want unsupported", mtStatus)
	}

	// /api/sources counts only the dialable endpoint as healthy.
	resp, err = http.Get(ts.URL + "/api/sources")
	if err != nil {
		t.Fatal(err)
	}
	var srcResp struct {
		Sources []struct {
			Name      string `json:"name"`
			Endpoints int    `json:"endpoints"`
			Healthy   int    `json:"healthy"`
		} `json:"sources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&srcResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(srcResp.Sources) == 0 {
		t.Fatal("expected a source row")
	}
	d := srcResp.Sources[0]
	if d.Endpoints != 2 || d.Healthy != 1 {
		t.Fatalf("source tally = %d endpoints / %d healthy, want 2 / 1 (unsupported excluded)", d.Endpoints, d.Healthy)
	}
}

func TestStrategySwitch(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "config.yaml"), "proxy: {}\n")
	_, mux := newTestMux(t, filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.json"), nil)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	for _, s := range []string{"latency", "priority", "weighted"} {
		req, _ := http.NewRequest("POST", ts.URL+"/api/strategy",
			bytes.NewBufferString(`{"strategy":"`+s+`"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, _ := http.DefaultClient.Do(req)
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Errorf("strategy %q: %s", s, raw)
		}
	}

	// Bad strategy should 400.
	req, _ := http.NewRequest("POST", ts.URL+"/api/strategy",
		bytes.NewBufferString(`{"strategy":"nope"}`))
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 400 {
		t.Errorf("bad strategy should 400, got %d", resp.StatusCode)
	}
}

func TestExposure_RoundTrips(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustWriteFile(t, cfgPath, "proxy: {}\n")
	mustWriteFile(t, filepath.Join(dir, ".env"), "")

	// The handler reads/writes .env from the current working directory.
	t.Chdir(dir)

	_, mux := newTestMux(t, cfgPath, filepath.Join(dir, "state.json"), nil)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// PUT LAN exposure with auth.
	payload := `{"exposure":"lan","auth":{"username":"u","password":"p"},"dashboard":{"username":"d","password":"dp"}}`
	req, _ := http.NewRequest("PUT", ts.URL+"/api/exposure", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT exposure: %s", raw)
	}

	raw, _ := os.ReadFile(".env")
	body := string(raw)
	for _, want := range []string{
		"MOAV_EXPOSURE=lan", "SOCKS5_BIND=0.0.0.0", "SOCKS5_USERNAME=u",
		"SOCKS5_PASSWORD=p", "MOAV_DASHBOARD_USER=d", "MOAV_DASHBOARD_PASS=dp",
	} {
		if !strings.Contains(body, want) {
			t.Errorf(".env missing %q after PUT — body:\n%s", want, body)
		}
	}

	// GET reports the new exposure mode + set flags. Because a dashboard
	// password is configured (MOAV_DASHBOARD_PASS), this request is treated as
	// authenticated and the stored secrets are revealed (for the dashboard's
	// recover/eye); they are masked only when the dashboard is open.
	resp, _ = http.Get(ts.URL + "/api/exposure")
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["exposure"] != "lan" {
		t.Errorf("GET exposure: want lan, got %v", got["exposure"])
	}
	if got["auth_set"] != true || got["dashboard_set"] != true {
		t.Errorf("expected auth_set + dashboard_set true, got %v / %v", got["auth_set"], got["dashboard_set"])
	}
	if got["secrets_revealed"] != true {
		t.Errorf("expected secrets_revealed=true when a dashboard password is set, got %v", got["secrets_revealed"])
	}
	if got["auth_password"] != "p" {
		t.Errorf("expected revealed password %q, got %v", "p", got["auth_password"])
	}
}

func TestExposure_MasksWhenDashboardOpen(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustWriteFile(t, cfgPath, "proxy: {}\n")
	mustWriteFile(t, filepath.Join(dir, ".env"), "")
	t.Chdir(dir)

	_, mux := newTestMux(t, cfgPath, filepath.Join(dir, "state.json"), nil)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Proxy password set, but NO dashboard password → panel is open, so the
	// stored secret must come back masked, not in the clear.
	payload := `{"exposure":"lan","auth":{"username":"u","password":"p"}}`
	req, _ := http.NewRequest("PUT", ts.URL+"/api/exposure", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	if _, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}

	resp, _ := http.Get(ts.URL + "/api/exposure")
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["auth_set"] != true {
		t.Errorf("expected auth_set true, got %v", got["auth_set"])
	}
	if got["secrets_revealed"] != false {
		t.Errorf("expected secrets_revealed=false with no dashboard password, got %v", got["secrets_revealed"])
	}
	if got["auth_password"] == "p" {
		t.Errorf("password must be masked when the dashboard is open, got %v", got["auth_password"])
	}
}

func TestBasicAuth_OnlyWhenEnvSet(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustWriteFile(t, cfgPath, "proxy: {}\n")

	// No env → 200.
	_, mux := newTestMux(t, cfgPath, filepath.Join(dir, "state.json"), nil)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	resp, _ := http.Get(ts.URL + "/api/endpoints")
	if resp.StatusCode != 200 {
		t.Errorf("no env set: expected 200, got %d", resp.StatusCode)
	}

	// With env → 401 without auth.
	t.Setenv("MOAV_DASHBOARD_USER", "admin")
	t.Setenv("MOAV_DASHBOARD_PASS", "secret")

	_, mux2 := newTestMux(t, cfgPath, filepath.Join(dir, "state.json"), nil)
	ts2 := httptest.NewServer(mux2)
	defer ts2.Close()

	resp, _ = http.Get(ts2.URL + "/api/endpoints")
	if resp.StatusCode != 401 {
		t.Errorf("with env, no auth: expected 401, got %d", resp.StatusCode)
	}

	// /api/healthz should still be 200 even with auth env set.
	resp, _ = http.Get(ts2.URL + "/api/healthz")
	if resp.StatusCode != 200 {
		t.Errorf("/api/healthz with auth env: expected 200, got %d", resp.StatusCode)
	}

	// With correct credentials → 200.
	req, _ := http.NewRequest("GET", ts2.URL+"/api/endpoints", nil)
	req.SetBasicAuth("admin", "secret")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 200 {
		t.Errorf("correct creds: expected 200, got %d", resp.StatusCode)
	}
}

const bundleBaseYAML = `subscription:
    sources: []
sidecars:
    masterdns:
        enabled: false
    amneziawg:
        enabled: false
    trusttunnel:
        enabled: false
    psiphon:
        enabled: false
    tor:
        enabled: false
`

type bundleUploadResp struct {
	SidecarsEnabled []string `json:"sidecars_enabled"`
	Warning         string   `json:"warning"`
	Result          struct {
		WireGuardConf string `json:"wireguard_conf"`
		Skipped       []struct {
			File   string `json:"file"`
			Reason string `json:"reason"`
		} `json:"skipped"`
	} `json:"result"`
}

// postBundle uploads files as a zip to handleBundleUpload. The handler extracts
// relative to the working directory, so callers t.Chdir into a temp dir first.
func postBundle(t *testing.T, s *Server, files map[string]string) bundleUploadResp {
	t.Helper()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, body := range files {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("bundle", "srv.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(zb.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/bundles", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.handleBundleUpload(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload status %d: %s", rec.Code, rec.Body)
	}
	var resp bundleUploadResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	if resp.Warning != "" {
		t.Fatalf("config not patched: %s", resp.Warning)
	}
	return resp
}

func TestBundleUpload_EnablesSuppliedSidecarsAndReportsSkipped(t *testing.T) {
	t.Chdir(t.TempDir())
	cfgPath := filepath.Join(".", "config.yaml")
	mustWriteFile(t, cfgPath, bundleBaseYAML)
	s, _ := newTestMux(t, cfgPath, "", nil)

	files := map[string]string{
		"srv/subscription.txt":             "vless://abc@example.com:443?type=tcp#s",
		"srv/moav-x-wg.conf":               "[Interface]\nPrivateKey = aaa\n",
		"srv/moav-x-wgws.conf":             "[Interface]\nPrivateKey = ccc\n",
		"srv/moav-x-awg.conf":              "[Interface]\nPrivateKey = bbb\nJc = 4\n",
		"srv/trusttunnel.toml":             "[endpoint]\nhostname = \"t.example.com\"\n",
		"srv/masterdns-client_config.toml": "DOMAINS = m.example.com\nENCRYPTION_KEY = 00ff\nDATA_ENCRYPTION_METHOD = 5\n",
	}
	resp := postBundle(t, s, files)

	if want := []string{"masterdns", "amneziawg", "trusttunnel"}; !reflect.DeepEqual(resp.SidecarsEnabled, want) {
		t.Errorf("sidecars_enabled = %v, want %v", resp.SidecarsEnabled, want)
	}
	cfg := mustLoadConfig(t, cfgPath)
	sc := cfg.Sidecars
	if !sc.MasterDNS.Enabled || !sc.AmneziaWG.Enabled || !sc.TrustTunnel.Enabled {
		t.Errorf("supplied sidecars not enabled: %+v", sc)
	}
	if sc.Psiphon.Enabled || sc.Tor.Enabled || sc.DNSTT.Enabled {
		t.Errorf("sidecars the bundle did not supply were enabled: %+v", sc)
	}

	if len(resp.Result.Skipped) != 1 || resp.Result.Skipped[0].File != "moav-x-wgws.conf" ||
		!strings.Contains(resp.Result.Skipped[0].Reason, "wstunnel") {
		t.Errorf("skipped = %+v", resp.Result.Skipped)
	}
	if _, err := os.Stat(filepath.Join("data", "srv", "moav-x-wgws.conf")); err != nil {
		t.Errorf("skipped file must stay on disk: %v", err)
	}
	if !strings.HasSuffix(resp.Result.WireGuardConf, "moav-x-wg.conf") {
		t.Errorf("wireguard_conf = %q", resp.Result.WireGuardConf)
	}

	before := readString(t, cfgPath)
	again := postBundle(t, s, files)
	if len(again.SidecarsEnabled) != 0 {
		t.Errorf("re-import enabled %v", again.SidecarsEnabled)
	}
	if after := readString(t, cfgPath); after != before {
		t.Errorf("re-import changed config.yaml:\n--- before\n%s\n--- after\n%s", before, after)
	}
}

func TestStartEnabledSidecars_SubsetOfInput(t *testing.T) {
	// Docker is absent in CI and present on some dev machines; both are valid.
	// What must hold either way: no panic, and every reported kind was asked for.
	s := &Server{}
	if got := s.startEnabledSidecars(nil); got != nil {
		t.Fatalf("no kinds: want nil, got %v", got)
	}
	in := []string{"amneziawg", "masterdns"}
	for _, kind := range s.startEnabledSidecars(in) {
		if kind != in[0] && kind != in[1] {
			t.Fatalf("reported a kind that was not requested: %q", kind)
		}
	}
}

func TestBundleUpload_NoSidecarConfigsEnablesNothing(t *testing.T) {
	t.Chdir(t.TempDir())
	cfgPath := filepath.Join(".", "config.yaml")
	mustWriteFile(t, cfgPath, bundleBaseYAML)
	s, _ := newTestMux(t, cfgPath, "", nil)

	resp := postBundle(t, s, map[string]string{
		"srv/subscription.txt": "vless://abc@example.com:443?type=tcp#s",
		"srv/moav-x-wg.conf":   "[Interface]\nPrivateKey = aaa\n",
	})
	if len(resp.SidecarsEnabled) != 0 || len(resp.Result.Skipped) != 0 {
		t.Errorf("sidecars_enabled = %v, skipped = %+v", resp.SidecarsEnabled, resp.Result.Skipped)
	}
	sc := mustLoadConfig(t, cfgPath).Sidecars
	for name, on := range map[string]bool{
		"masterdns": sc.MasterDNS.Enabled, "amneziawg": sc.AmneziaWG.Enabled, "trusttunnel": sc.TrustTunnel.Enabled,
		"psiphon": sc.Psiphon.Enabled, "tor": sc.Tor.Enabled, "dnstt": sc.DNSTT.Enabled,
	} {
		if on {
			t.Errorf("%s enabled by a bundle with no sidecar config", name)
		}
	}
}
