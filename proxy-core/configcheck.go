package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/MotherofallVPNs/moav-client/proxy-core/dockerctl"
)

// core describes how to validate a generated config with the real binary
// before it replaces the one the sidecar is running.
type core struct {
	service  string   // docker-compose service name
	binary   string   // binary name, locally or inside the container
	args     []string // check arguments; the config path is appended
	mountDir string   // where the container sees proxy-core's data/ dir
}

var (
	singboxCore = core{service: "singbox", binary: "sing-box", args: []string{"check", "-c"}, mountDir: "/etc/sing-box"}
	xrayCore    = core{service: "xray", binary: "xray", args: []string{"run", "-test", "-c"}, mountDir: "/etc/xray"}
)

// errCheckSkipped wraps the reason a check could not run; the config is
// then committed unchecked, as before the check existed.
type errCheckSkipped struct{ reason string }

func (e errCheckSkipped) Error() string { return e.reason }

// checkExitSkip is returned by the in-container wrapper when the candidate
// file is not visible there (output_path outside the shared data/ dir).
const checkExitSkip = 125

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// check returns nil if the binary accepts path, errCheckSkipped if it could
// not be run, or an error carrying the binary's complaint if it rejected it.
func (c core) check(ctx context.Context, path string) error {
	if bin, err := exec.LookPath(c.binary); err == nil {
		out, err := exec.CommandContext(ctx, bin, append(c.args, path)...).CombinedOutput()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return errors.New(lastLine(out))
		}
		if err != nil {
			return errCheckSkipped{fmt.Sprintf("run %s: %v", c.binary, err)}
		}
		return nil
	}
	if !dockerctl.Available() {
		return errCheckSkipped{"no local " + c.binary + " binary and no docker socket"}
	}
	dc := dockerctl.New()
	id, err := dc.FindContainerByService(ctx, c.service)
	if err != nil || id == "" {
		return errCheckSkipped{fmt.Sprintf("no %s container (%v)", c.service, err)}
	}
	inPath := c.mountDir + "/" + filepath.Base(path)
	script := `[ -f "$1" ] || exit 125; exec ` + c.binary + " " + strings.Join(c.args, " ") + ` "$1"`
	cmd := []string{"sh", "-c", script, "sh", inPath}
	waitUntil := time.Now().Add(15 * time.Second)
	for {
		code, out, err := dc.Exec(ctx, id, cmd)
		switch {
		case errors.Is(err, dockerctl.ErrNotRunning):
			// compose starts the sidecar alongside proxy-core; give it a moment.
			if time.Now().After(waitUntil) {
				return errCheckSkipped{c.service + " container not running"}
			}
			select {
			case <-ctx.Done():
				return errCheckSkipped{c.service + " container not running"}
			case <-time.After(time.Second):
			}
			continue
		case err != nil:
			return errCheckSkipped{fmt.Sprintf("docker exec: %v", err)}
		case code == 0:
			return nil
		case code >= checkExitSkip:
			return errCheckSkipped{fmt.Sprintf("%s cannot see %s or run %s (exit %d)", c.service, inPath, c.binary, code)}
		default:
			return errors.New(lastLine(out))
		}
	}
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(ansiRe.ReplaceAllString(string(out), "")), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// commitConfig writes content next to path, has check validate it, and only
// then renames it over path. A rejected config is kept at path+".rejected"
// and path is left untouched, so one bad field never replaces a working
// config. changed reports whether path now holds different bytes.
func commitConfig(path string, content []byte, name string, check func(context.Context, string) error) (changed bool, err error) {
	newHash := sha256.Sum256(content)
	var oldHash [32]byte
	if old, err := os.ReadFile(path); err == nil {
		oldHash = sha256.Sum256(old)
	}
	ext := filepath.Ext(path)
	candidate := strings.TrimSuffix(path, ext) + ".candidate" + ext
	if err := os.WriteFile(candidate, content, 0o644); err != nil {
		return false, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var skipped errCheckSkipped
	switch cerr := check(ctx, candidate); {
	case cerr == nil:
	case errors.As(cerr, &skipped):
		log.Printf("%s: config check skipped: %v", name, skipped)
	default:
		rejected := path + ".rejected"
		if rerr := os.Rename(candidate, rejected); rerr != nil {
			_ = os.Remove(candidate)
			rejected = "(not saved: " + rerr.Error() + ")"
		}
		return false, fmt.Errorf("generated config rejected by %s check, keeping previous %s; new config at %s: %s", name, path, rejected, cerr)
	}

	if err := os.Rename(candidate, path); err != nil {
		return false, err
	}
	_ = os.Remove(path + ".rejected")
	return oldHash != newHash, nil
}
