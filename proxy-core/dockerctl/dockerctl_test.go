package dockerctl

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func frame(stream byte, payload string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	return append(h, payload...)
}

func TestDemux(t *testing.T) {
	var in bytes.Buffer
	in.Write(frame(1, "hello "))
	in.Write(frame(2, "FATAL bad"))
	in.Write(frame(1, ""))
	out, err := demux(&in)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello FATAL bad" {
		t.Fatalf("demux = %q", out)
	}
}

func TestDemuxTruncatedFrame(t *testing.T) {
	f := frame(1, "abcdef")
	if _, err := demux(bytes.NewReader(f[:10])); err == nil {
		t.Fatal("truncated frame should error")
	}
}
