//go:build windows

package service

import (
	"strings"
	"testing"
)

func TestBuildVBSLauncher(t *testing.T) {
	vbs, err := buildVBSLauncher(`C:\Program Files\repokeep\repokeep.exe`, `C:\Users\alice\my config\custom.toml`)
	if err != nil {
		t.Fatalf("buildVBSLauncher: %v", err)
	}
	if !strings.Contains(vbs, `--config ""C:\Users\alice\my config\custom.toml""`) {
		t.Fatalf("expected --config in VBS launcher, got: %s", vbs)
	}
	if _, err := buildVBSLauncher("bad\npath.exe", ""); err == nil {
		t.Fatal("expected newline in binaryPath to be rejected")
	}
}
