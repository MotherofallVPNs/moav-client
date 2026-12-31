package prober

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
)

// TestProbeAll_SkipsDisabled asserts that disabled endpoints are passed
// through unchanged AND excluded from the cycle summary's numerator and
// denominator. This is the contract the dashboard relies on so a toggled-off
// row doesn't masquerade as unhealthy in the Debug tab.
func TestProbeAll_SkipsDisabled(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	p := New()

	// One disabled endpoint with a nonsense address. If we don't short-circuit,
	// the dial will time out and Status will be set. We assert that it stays
	// untouched ("preserved-status") below.
	disabled := subscription.Endpoint{
		ID:       "vless:disabled.example:443",
		Name:     "off-endpoint",
		Protocol: "vless",
		Address:  "disabled.example:443",
		Status:   "preserved-status",
		Enabled:  false,
	}

	results := p.ProbeAll([]subscription.Endpoint{disabled})
	if got := results[0].Status; got != "preserved-status" {
		t.Errorf("disabled endpoint status: want preserved-status, got %q", got)
	}

	out := buf.String()
	if strings.Contains(out, "endpoints unhealthy") {
		t.Errorf("cycle summary should not flag disabled endpoint as unhealthy; got: %s", out)
	}
	if !strings.Contains(out, "1 disabled") && !strings.Contains(out, "(1 disabled)") {
		// When ALL inputs are disabled there's no probedCount > 0, so no
		// summary line is emitted at all. That's also fine — silent vs
		// "(1 disabled)" appended to "all N ok". Either is acceptable.
		if strings.Contains(out, "probe cycle:") {
			t.Errorf("cycle summary missing disabled-count suffix when present; got: %s", out)
		}
	}
}

// TestProbeOne_UndialableNeverOk asserts the prober reports "unsupported" (not
// "ok") for an endpoint with no dial path — e.g. an mtproxy entry neither core
// can express, left with no socks5_addr. A raw TCP connect to its reachable
// address would otherwise mis-report it healthy. The remote here is a live TCP
// listener precisely to prove we DON'T fall back to probing it.
func TestProbeOne_UndialableNeverOk(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	p := New()
	ep := subscription.Endpoint{
		ID:       "mtproxy:" + ln.Addr().String(),
		Protocol: "mtproxy",
		Address:  ln.Addr().String(), // reachable, but not a dial path
		Enabled:  true,
	}
	got := p.ProbeOne(ep)
	if got.Status != "unsupported" {
		t.Fatalf("undialable endpoint status = %q, want unsupported", got.Status)
	}
	if got.LatencyMs != -1 {
		t.Fatalf("undialable endpoint latency = %d, want -1", got.LatencyMs)
	}
}

// TestProbeAll_UnsupportedNotUnhealthy asserts endpoints with no dial path are
// kept out of the cycle summary's unhealthy numerator/denominator (like
// disabled ones) and reported under an "(N unsupported)" suffix instead of
// flagging the whole cycle WARN.
func TestProbeAll_UnsupportedNotUnhealthy(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	p := New()
	p.Target = "127.0.0.1:80" // not :443, so the mock SOCKS needs no TLS

	ok := subscription.Endpoint{
		ID: "ok:x", Protocol: "vless", Enabled: true,
		Config: map[string]string{"socks5_addr": liveSOCKS(t)},
	}
	unsupported := subscription.Endpoint{
		ID: "mtproxy:y", Protocol: "mtproxy", Address: "example.invalid:443", Enabled: true,
	}

	results := p.ProbeAll([]subscription.Endpoint{ok, unsupported})

	var statuses = map[string]string{}
	for _, r := range results {
		statuses[r.ID] = r.Status
	}
	if statuses["mtproxy:y"] != "unsupported" {
		t.Fatalf("mtproxy status = %q, want unsupported", statuses["mtproxy:y"])
	}
	out := buf.String()
	if strings.Contains(out, "endpoints unhealthy") {
		t.Errorf("unsupported endpoint must not flag the cycle unhealthy; got: %s", out)
	}
	if !strings.Contains(out, "unsupported)") {
		t.Errorf("cycle summary should note the unsupported count; got: %s", out)
	}
}

// liveSOCKS starts a mock SOCKS5 proxy that grants every CONNECT immediately.
func liveSOCKS(t *testing.T) string {
	t.Helper()
	return slowSOCKS(t, 0)
}

// slowSOCKS answers the SOCKS5 greeting at once and the CONNECT after delay,
// like Xray's XDNS outbound does under a slow handshake.
func slowSOCKS(t *testing.T, delay time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 262)
				if _, err := io.ReadFull(c, buf[:3]); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 0})
				if _, err := io.ReadFull(c, buf[:4]); err != nil {
					return
				}
				n := map[byte]int{1: 4, 4: 16}[buf[3]]
				if buf[3] == 3 {
					if _, err := io.ReadFull(c, buf[:1]); err != nil {
						return
					}
					n = int(buf[0])
				}
				if _, err := io.ReadFull(c, buf[:n+2]); err != nil {
					return
				}
				time.Sleep(delay)
				_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				_, _ = io.Copy(io.Discard, c)
			}(c)
		}
	}()
	return ln.Addr().String()
}

// selfSignedCert mints a throwaway TLS cert for the mock tunnel target.
func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "probe-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"probe-test"},
	}
	der, err := x509.CreateCertificate(crand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// socksGrantThenSlowTLS is a mock SOCKS5 proxy that grants every CONNECT
// immediately — like an instant-granting outbound — then plays the role of a
// TLS :443 target that waits tlsDelay before completing the handshake. The
// client's probe therefore only observes the round-trip in the TLS step, so if
// the measured latency includes that delay we know it's timed after the
// handshake and not at the CONNECT grant.
func socksGrantThenSlowTLS(t *testing.T, tlsDelay time.Duration) string {
	t.Helper()
	cert := selfSignedCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 262)
				if _, err := io.ReadFull(c, buf[:3]); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 0})
				if _, err := io.ReadFull(c, buf[:4]); err != nil {
					return
				}
				n := map[byte]int{1: 4, 4: 16}[buf[3]]
				if buf[3] == 3 {
					if _, err := io.ReadFull(c, buf[:1]); err != nil {
						return
					}
					n = int(buf[0])
				}
				if _, err := io.ReadFull(c, buf[:n+2]); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}) // grant now
				time.Sleep(tlsDelay)
				tconn := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				_ = tconn.Handshake()
				_, _ = io.Copy(io.Discard, tconn)
			}(c)
		}
	}()
	return ln.Addr().String()
}

// TestSocksConnect_LatencyIncludesTLSHandshake pins the measurement point:
// "ok" latency for a :443 probe must include the TLS round-trip, so an
// instant-CONNECT-granting outbound no longer reads a misleading ~1ms and the
// latency strategy compares like with like.
func TestSocksConnect_LatencyIncludesTLSHandshake(t *testing.T) {
	const delay = 200 * time.Millisecond
	addr := socksGrantThenSlowTLS(t, delay)
	p := New()
	p.Timeout = 3 * time.Second
	// default target 1.1.1.1:443 → port 443 → TLS step runs

	ep := subscription.Endpoint{ID: "x", Enabled: true, Config: map[string]string{"socks5_addr": addr}}
	got := p.ProbeOne(ep)
	if got.Status != "ok" {
		t.Fatalf("status = %q, want ok", got.Status)
	}
	if got.LatencyMs < delay.Milliseconds() {
		t.Fatalf("latency %dms < TLS delay %dms — latency not measured after the TLS handshake", got.LatencyMs, delay.Milliseconds())
	}
}

func TestProbeOne_PerEndpointTimeout(t *testing.T) {
	addr := slowSOCKS(t, 300*time.Millisecond)
	p := New()
	p.Timeout = 100 * time.Millisecond
	p.Target = "127.0.0.1:80" // not :443, so no TLS step

	ep := subscription.Endpoint{ID: "x", Enabled: true, Config: map[string]string{"socks5_addr": addr}}
	if got := p.ProbeOne(ep).Status; got != "timeout" {
		t.Fatalf("default timeout: status = %q, want timeout", got)
	}
	ep.Config["probe_timeout"] = "2s"
	if got := p.ProbeOne(ep).Status; got != "ok" {
		t.Fatalf("probe_timeout=2s: status = %q, want ok", got)
	}
	ep.Config["probe_timeout"] = "bogus"
	if got := p.ProbeOne(ep).Status; got != "timeout" {
		t.Fatalf("unparseable probe_timeout must fall back to the default: status = %q", got)
	}
}
