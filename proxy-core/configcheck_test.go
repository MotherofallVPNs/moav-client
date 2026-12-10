package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func pass(context.Context, string) error { return nil }
func reject(context.Context, string) error {
	return errors.New("initialize outbound[3]: unknown uTLS fingerprint: unsafe")
}
func skip(context.Context, string) error { return errCheckSkipped{"no docker"} }

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCommitConfigPassAndUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "singbox.json")
	changed, err := commitConfig(path, []byte("v1"), "singbox", pass)
	if err != nil || !changed {
		t.Fatalf("first commit: changed=%v err=%v", changed, err)
	}
	changed, err = commitConfig(path, []byte("v1"), "singbox", pass)
	if err != nil || changed {
		t.Fatalf("identical commit: changed=%v err=%v", changed, err)
	}
	if readFile(t, path) != "v1" {
		t.Fatal("config not written")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "singbox.candidate.json")); !os.IsNotExist(err) {
		t.Fatal("candidate file left behind")
	}
}

// A rejected config must never replace the running one.
func TestCommitConfigRejectKeepsPrevious(t *testing.T) {
	path := filepath.Join(t.TempDir(), "singbox.json")
	if _, err := commitConfig(path, []byte("good"), "singbox", pass); err != nil {
		t.Fatal(err)
	}
	changed, err := commitConfig(path, []byte("bad"), "singbox", reject)
	if err == nil || changed {
		t.Fatalf("rejected commit: changed=%v err=%v", changed, err)
	}
	if readFile(t, path) != "good" {
		t.Fatal("previous good config was overwritten")
	}
	if readFile(t, path+".rejected") != "bad" {
		t.Fatal("rejected config not kept for inspection")
	}

	// The next good commit clears the stale .rejected file.
	if _, err := commitConfig(path, []byte("good2"), "singbox", pass); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".rejected"); !os.IsNotExist(err) {
		t.Fatal("stale .rejected not removed after a good commit")
	}
}

func TestCommitConfigRejectWithNoPrevious(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xray.json")
	if _, err := commitConfig(path, []byte("bad"), "xray", reject); err == nil {
		t.Fatal("want rejection error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("rejected config must not be installed when none existed")
	}
}

// Without docker or a local binary the check is best-effort: commit anyway.
func TestCommitConfigSkippedCheckCommits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "singbox.json")
	changed, err := commitConfig(path, []byte("v1"), "singbox", skip)
	if err != nil || !changed || readFile(t, path) != "v1" {
		t.Fatalf("skipped check should commit: changed=%v err=%v", changed, err)
	}
}

func TestLastLineStripsANSI(t *testing.T) {
	out := []byte("Xray 26.11.9\n\x1b[31mFATAL\x1b[0m[0000] decode short_id: odd length\n\n")
	if got := lastLine(out); got != "FATAL[0000] decode short_id: odd length" {
		t.Fatalf("lastLine = %q", got)
	}
}
