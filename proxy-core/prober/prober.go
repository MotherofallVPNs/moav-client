// Package prober measures endpoint reachability and latency via TCP connect.
package prober

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/MotherofallVPNs/moav-client/proxy-core/subscription"
	"golang.org/x/net/proxy"
)

const (
	defaultTimeout  = 10 * time.Second
	defaultInterval = 30 * time.Second
	maxParallel     = 10
)

// Prober measures latency for a slice of Endpoints.
type Prober struct {
	Timeout  time.Duration
	Target   string // host:port tunneled through SOCKS probes; default 1.1.1.1:443
	interval time.Duration
}

// New returns a Prober with default settings.
func New() *Prober {
	return &Prober{
		Timeout:  defaultTimeout,
		interval: defaultInterval,
	}
}

// ProbeAll probes all endpoints concurrently (max 10 parallel) and returns
// the updated slice. The input slice is not modified; a new slice is returned.
// After every pass we emit a single summary log line — INFO when everything
// is healthy, WARN with the failing endpoint names when not — so operators
// can spot trouble in the Debug tab without trawling each per-endpoint line
// (those stay at INFO level because one peer down isn't a system error).
func (p *Prober) ProbeAll(endpoints []subscription.Endpoint) []subscription.Endpoint {
	sem := make(chan struct{}, maxParallel)
	results := make([]subscription.Endpoint, len(endpoints))

	var wg sync.WaitGroup
	var disabledCount int
	for i, ep := range endpoints {
		// Disabled endpoints are passthrough: copy through unchanged so
		// the balancer pool slot stays present but we don't probe them.
		// Otherwise they'd skew the cycle's unhealthy count and waste
		// SOCKS5 dials against ports the user intentionally turned off.
		if !ep.Enabled {
			results[i] = ep
			disabledCount++
			continue
		}
		wg.Add(1)
		go func(idx int, e subscription.Endpoint) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = p.ProbeOne(e)
		}(i, ep)
	}
	wg.Wait()

	// Emit a roll-up so the Debug tab has a single line per cycle showing
	// who's down. We compose the message such that classifyLevel in logbus
	// flags it warn when there are failures. Disabled endpoints are
	// excluded from both numerator and denominator — they're intentionally
	// off, not unhealthy.
	var down []string
	probedCount := 0
	unsupportedCount := 0
	for _, ep := range results {
		if !ep.Enabled {
			continue
		}
		// "unsupported" endpoints have no dial path; they're not transiently
		// unhealthy, so keep them out of both numerator and denominator the
		// same way disabled endpoints are — they'd otherwise show up as a
		// permanent failure that no restart can clear.
		if ep.Status == "unsupported" {
			unsupportedCount++
			continue
		}
		probedCount++
		switch ep.Status {
		case "error", "timeout":
			label := ep.Name
			if label == "" {
				label = ep.ID
			}
			down = append(down, label)
		}
	}
	suffix := ""
	if disabledCount > 0 {
		suffix += fmt.Sprintf(" (%d disabled)", disabledCount)
	}
	if unsupportedCount > 0 {
		suffix += fmt.Sprintf(" (%d unsupported)", unsupportedCount)
	}
	if len(down) > 0 {
		log.Printf("probe cycle: WARN %d/%d endpoints unhealthy: %s%s",
			len(down), probedCount, strings.Join(down, ", "), suffix)
	} else if probedCount > 0 {
		log.Printf("probe cycle: all %d endpoints ok%s", probedCount, suffix)
	}

	return results
}

// ProbeOne probes a single endpoint and returns a copy with updated
// LatencyMs and Status fields.
//
// When Config["socks5_addr"] is set (sing-box dialer or sidecar mode), we
// probe that local SOCKS5 port — which validates the whole tunnel reachability
// through sing-box, not just remote TCP connectivity. Otherwise we fall back
// to a raw TCP connect against ep.Address.
func (p *Prober) ProbeOne(ep subscription.Endpoint) subscription.Endpoint {
	updated := ep // copy

	// An endpoint the client can't dial must never be reported "ok". When the
	// config generators drop an endpoint (e.g. an mtproxy entry neither sing-box
	// nor xray can express) it keeps no socks5_addr; a raw TCP connect to the
	// remote would still succeed and mis-report it healthy, letting the balancer
	// rank or display a dead endpoint as live. Mark it "unsupported" instead —
	// the balancer only ever selects "ok" endpoints, so it's left out.
	if !ep.HasDialPath() {
		updated.LatencyMs = -1
		updated.Status = "unsupported"
		log.Printf("probe %s: status=unsupported — no dial path (protocol %s has no socks5_addr)", ep.Label(), ep.Protocol)
		return updated
	}

	probedAddr := ep.Address
	timeout := p.Timeout
	if d, err := time.ParseDuration(ep.Config["probe_timeout"]); err == nil && d > 0 {
		timeout = d
	}
	// One probe attempt against whichever address applies to this endpoint.
	// SOCKS5 probe (socks5_addr set) sends a CONNECT to a well-known target so
	// the measurement reflects the whole tunnel, not just the loopback.
	attempt := func() (int64, string, error) {
		if socksAddr := ep.Config["socks5_addr"]; socksAddr != "" {
			probedAddr = socksAddr
			return socksConnect(socksAddr, p.probeTarget(), timeout)
		}
		if ep.Protocol == "sidecar" {
			probedAddr = "127.0.0.1:1080"
			return tcpConnect("127.0.0.1:1080", timeout)
		}
		return tcpConnect(ep.Address, timeout)
	}

	lat, status, perr := attempt()
	// One retry on failure to ride out a transient blip — a momentary Reality
	// handshake failure, a brief network hiccup, a sidecar mid-restart —
	// so a healthy endpoint doesn't flap to "error" for a whole 30s cycle.
	// Oks are never retried.
	if status != "ok" {
		time.Sleep(300 * time.Millisecond)
		lat, status, perr = attempt()
	}
	updated.LatencyMs, updated.Status = lat, status

	// Include the failure reason so the Debug tab shows WHY an endpoint is
	// unhealthy, not just that it is. classifyLevel flags status=error/timeout
	// probe lines as warn so they surface above the info stream.
	if updated.Status == "ok" {
		log.Printf("probe %s via %s: status=ok latency=%dms", ep.Label(), probedAddr, updated.LatencyMs)
	} else {
		reason := "unknown"
		if perr != nil {
			reason = perr.Error()
		}
		log.Printf("probe %s via %s: status=%s latency=%dms — %s",
			ep.Label(), probedAddr, updated.Status, updated.LatencyMs, reason)
	}
	return updated
}

// probeTarget is the host:port we tunnel to during SOCKS probes. cloudflare-dns
// over 443 is cheap to dial and tolerates random TLS handshakes.
func (p *Prober) probeTarget() string {
	if p.Target != "" {
		return p.Target
	}
	return "1.1.1.1:443"
}

// Run starts a background loop that probes the endpoints returned by fetch
// every interval until ctx is done. fetch is called fresh on each cycle so
// the prober always works against the LIVE balancer pool — that way user
// PATCHes from the dashboard (enable/disable, priority) survive the probe
// loop instead of being clobbered by a stale snapshot.
//
// Updated endpoints are sent on the returned channel after each pass.
func (p *Prober) Run(ctx context.Context, fetch func() []subscription.Endpoint) <-chan []subscription.Endpoint {
	ch := make(chan []subscription.Endpoint, 1)

	go func() {
		defer close(ch)
		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()

		send := func() {
			updated := p.ProbeAll(fetch())
			select {
			case ch <- updated:
			default:
			}
		}

		send() // initial pass
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				send()
			}
		}
	}()

	return ch
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// tcpConnect dials addr via TCP and returns (latencyMs, status).
// status is one of "ok", "timeout", "error".
func tcpConnect(addr string, timeout time.Duration) (int64, string, error) {
	start := time.Now()
	conn, err := net.DialTimeout("tcp", addr, timeout)
	elapsed := time.Since(start).Milliseconds()

	if err != nil {
		if isTimeout(err) {
			return elapsed, "timeout", err
		}
		return elapsed, "error", err
	}
	conn.Close()
	return elapsed, "ok", nil
}

// isTimeout checks whether an error is a network timeout.
func isTimeout(err error) bool {
	if netErr, ok := err.(net.Error); ok {
		return netErr.Timeout()
	}
	return false
}

// socksConnect SOCKS5-dials target through proxyAddr and measures end-to-end
// time. A successful TCP CONNECT through sing-box implies the full chain
// (sing-box outbound -> moav server -> target) is alive.
func socksConnect(proxyAddr, target string, timeout time.Duration) (int64, string, error) {
	start := time.Now()
	dialer, err := proxy.SOCKS5("tcp", proxyAddr, nil, &net.Dialer{Timeout: timeout})
	if err != nil {
		return time.Since(start).Milliseconds(), "error", err
	}
	cdialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		// Fallback to plain Dial.
		conn, derr := dialer.Dial("tcp", target)
		elapsed := time.Since(start).Milliseconds()
		if derr != nil {
			if isTimeout(derr) {
				return elapsed, "timeout", derr
			}
			return elapsed, "error", derr
		}
		conn.Close()
		return elapsed, "ok", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, derr := cdialer.DialContext(ctx, "tcp", target)
	if derr != nil {
		elapsed := time.Since(start).Milliseconds()
		if isTimeout(derr) {
			return elapsed, "timeout", derr
		}
		return elapsed, "error", derr
	}
	defer conn.Close()
	// A granted CONNECT alone doesn't prove the tunnel works AND isn't a fair
	// latency measure: some outbounds (xray's xhttp, sing-box's lazy dialers)
	// grant CONNECT instantly and only dial upstream on first byte, so a dead
	// tunnel still probes ~1ms "ok" and a live one reads ~1ms while sing-box
	// endpoints that dial eagerly read the real round-trip. That skews the
	// latency strategy toward the instant-granters. So when the target is a
	// :443 host (the default 1.1.1.1:443 is) we drive a real TLS handshake
	// through the tunnel and measure latency AT ITS COMPLETION — the same
	// end-to-end work for every endpoint, making the numbers comparable.
	if _, port, perr := net.SplitHostPort(target); perr == nil && port == "443" {
		_ = conn.SetDeadline(time.Now().Add(timeout))
		tconn := tls.Client(conn, &tls.Config{InsecureSkipVerify: true})
		if herr := tconn.Handshake(); herr != nil {
			elapsed := time.Since(start).Milliseconds()
			if isTimeout(herr) {
				return elapsed, "timeout", fmt.Errorf("tunnel TLS handshake: %w", herr)
			}
			return elapsed, "error", fmt.Errorf("tunnel TLS handshake: %w", herr)
		}
	}
	// Measured after the TLS handshake (when one ran) so "ok" latency reflects
	// the full end-to-end tunnel round-trip, not just the CONNECT grant.
	return time.Since(start).Milliseconds(), "ok", nil
}
