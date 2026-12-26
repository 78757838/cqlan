//go:build !windows

package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
)

func TestRestartServiceForControlScript(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	ctl := filepath.Join(dir, "control")
	script := "#!/bin/sh\necho \"$@\" >> " + logPath + "\nexit 0\n"
	if err := os.WriteFile(ctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Service: config.ServiceConfig{Control: ctl}}
	if err := RestartServiceFor(c, "rawgre"); err != nil {
		t.Fatalf("RestartServiceFor: %v", err)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != "restart rawgre" {
		t.Fatalf("ctl args = %q, want %q", strings.TrimSpace(string(b)), "restart rawgre")
	}
}

func TestRestartServiceForControlFailure(t *testing.T) {
	dir := t.TempDir()
	ctl := filepath.Join(dir, "control")
	if err := os.WriteFile(ctl, []byte("#!/bin/sh\necho boom >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Service: config.ServiceConfig{Control: ctl}}
	err := RestartServiceFor(c, "sing-box")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected failure with stderr, got %v", err)
	}
}
