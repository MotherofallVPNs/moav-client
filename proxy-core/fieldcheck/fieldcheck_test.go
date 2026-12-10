package fieldcheck

import "testing"

func TestFlow(t *testing.T) {
	for in, want := range map[string][2]string{
		"":                               {"", ""},
		"xtls-rprx-vision":               {"xtls-rprx-vision", "xtls-rprx-vision"},
		"xtls-rprx-vision-udp443":        {"", "xtls-rprx-vision-udp443"},
		"xtls-rprx-vision-udp443-udp443": {"", ""},
		"none":                           {"", ""},
	} {
		if got := SingboxFlow(in); got != want[0] {
			t.Errorf("SingboxFlow(%q) = %q, want %q", in, got, want[0])
		}
		if got := XrayFlow(in); got != want[1] {
			t.Errorf("XrayFlow(%q) = %q, want %q", in, got, want[1])
		}
	}
}

func TestFingerprint(t *testing.T) {
	for in, want := range map[string]string{
		"": "chrome", "random": "chrome", "unsafe": "chrome", "hellochrome_120": "chrome", "none": "chrome",
		"qq": "qq", "QQ": "qq", " Firefox ": "firefox", "360": "360", "randomized": "randomized", "ios": "ios",
	} {
		if got := Fingerprint(in); got != want {
			t.Errorf("Fingerprint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRealityPublicKey(t *testing.T) {
	const raw = "Bjr3tPU92HkYgcTxI0a0EQLeNnk48qvNr_o-Tewlayw"
	for _, in := range []string{raw, raw + "=", "Bjr3tPU92HkYgcTxI0a0EQLeNnk48qvNr/o+Tewlayw", "Bjr3tPU92HkYgcTxI0a0EQLeNnk48qvNr/o+Tewlayw="} {
		got, err := RealityPublicKey(in)
		if err != nil || got != raw {
			t.Errorf("RealityPublicKey(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "c2hvcnQ", "not*base64!", "06daf7b4f53dd8791881c4f12346b41102de367938f2abcdaffa3e4dec256b2c"} {
		if _, err := RealityPublicKey(in); err == nil {
			t.Errorf("RealityPublicKey(%q) should fail", in)
		}
	}
}

func TestRealityShortID(t *testing.T) {
	for _, ok := range []string{"", "ab", "0123456789abcdef", "ABCD"} {
		if err := RealityShortID(ok); err != nil {
			t.Errorf("RealityShortID(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"abc", "cfe08c23a85f24@GEMINI_PR", "0123456789abcdef01", "zz"} {
		if err := RealityShortID(bad); err == nil {
			t.Errorf("RealityShortID(%q) should fail", bad)
		}
	}
}

func TestHostPort(t *testing.T) {
	if h, p, err := HostPort("example.com:443"); err != nil || h != "example.com" || p != 443 {
		t.Fatalf("HostPort ok case: %q %d %v", h, p, err)
	}
	if _, p, err := HostPort("[2001:db8::1]:65535"); err != nil || p != 65535 {
		t.Fatalf("HostPort v6: %d %v", p, err)
	}
	for _, bad := range []string{":443", "1.2.3.4:0", "1.2.3.4:65536", "1.2.3.4:114514", "1.2.3.4:x", "1.2.3.4"} {
		if _, _, err := HostPort(bad); err == nil {
			t.Errorf("HostPort(%q) should fail", bad)
		}
	}
}

func TestURLPath(t *testing.T) {
	for _, ok := range []string{"", "/ws", "/a%2Fb", "/x?ed=2048"} {
		if err := URLPath(ok); err != nil {
			t.Errorf("URLPath(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"/a%..", "/%zz", "/%"} {
		if err := URLPath(bad); err == nil {
			t.Errorf("URLPath(%q) should fail", bad)
		}
	}
}
