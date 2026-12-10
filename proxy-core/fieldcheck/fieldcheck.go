// Package fieldcheck validates and normalises subscription fields before the
// sing-box and Xray generators emit them. Both cores load one config file for
// every endpoint, so a single value they reject takes down every exit; the
// generators use these helpers to coerce or drop such endpoints instead.
package fieldcheck

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// FlowVision is the only VLESS flow sing-box accepts.
const FlowVision = "xtls-rprx-vision"

// FlowVisionUDP443 is additionally accepted by Xray.
const FlowVisionUDP443 = "xtls-rprx-vision-udp443"

// SingboxFlow returns f if sing-box accepts it, else "" (no flow).
func SingboxFlow(f string) string {
	if f == FlowVision {
		return f
	}
	return ""
}

// XrayFlow returns f if Xray accepts it, else "" (no flow).
func XrayFlow(f string) string {
	if f == FlowVision || f == FlowVisionUDP443 {
		return f
	}
	return ""
}

// uTLS fingerprint names accepted by both sing-box >= 1.12 and Xray.
var fingerprints = map[string]bool{
	"chrome": true, "firefox": true, "safari": true, "edge": true,
	"ios": true, "android": true, "360": true, "qq": true, "randomized": true,
}

// Fingerprint lower-cases fp and maps anything outside the shared uTLS set to
// "chrome". "random" also maps to chrome: it re-rolls on every restart.
func Fingerprint(fp string) string {
	fp = strings.ToLower(strings.TrimSpace(fp))
	if fingerprints[fp] {
		return fp
	}
	return "chrome"
}

// Key32 decodes a 32-byte X25519 key given as base64 (url or std, padded or
// not).
func Key32(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("key is empty")
	}
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			if len(b) != 32 {
				return nil, fmt.Errorf("key decodes to %d bytes, want 32", len(b))
			}
			return b, nil
		}
	}
	return nil, errors.New("key is not base64")
}

// RealityPublicKey validates pbk and returns it in the unpadded base64url
// form both cores decode.
func RealityPublicKey(pbk string) (string, error) {
	b, err := Key32(pbk)
	if err != nil {
		return "", fmt.Errorf("reality public_key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// RealityShortID checks that sid is even-length hex of at most 8 bytes.
// Empty is valid.
func RealityShortID(sid string) error {
	if len(sid) > 16 {
		return fmt.Errorf("reality short_id is %d chars, max 16", len(sid))
	}
	if _, err := hex.DecodeString(sid); err != nil {
		return fmt.Errorf("reality short_id: %w", err)
	}
	return nil
}

// HostPort splits addr and requires a non-empty host and a port in 1-65535.
func HostPort(addr string) (string, int, error) {
	host, p, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, err
	}
	if host == "" {
		return "", 0, fmt.Errorf("missing server in %q", addr)
	}
	port, err := strconv.Atoi(p)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("server port %q out of range", p)
	}
	return host, port, nil
}

// URLPath reports whether p survives the URL-path parse the cores run on
// transport paths (a stray "%.." is fatal there). p is emitted unchanged.
func URLPath(p string) error {
	if _, err := url.PathUnescape(p); err != nil {
		return fmt.Errorf("path: %w", err)
	}
	return nil
}
