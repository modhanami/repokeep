package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

func TestSplitEditorCommand(t *testing.T) {
	parts, err := splitEditorCommand(`"C:\Program Files\Editor\editor.exe" --wait`)
	if err != nil {
		t.Fatalf("splitEditorCommand: %v", err)
	}
	if len(parts) != 2 || parts[0] != `C:\Program Files\Editor\editor.exe` || parts[1] != "--wait" {
		t.Fatalf("unexpected parts: %#v", parts)
	}
	if _, err := splitEditorCommand("   "); err == nil {
		t.Fatal("expected whitespace-only editor command to fail")
	}
	if _, err := splitEditorCommand(`"unterminated`); err == nil {
		t.Fatal("expected unterminated quote to fail")
	}
	if runtime.GOOS == "windows" {
		winParts, err := splitEditorCommand(`C:\Tools\O'Brien\editor.exe --wait`)
		if err != nil {
			t.Fatalf("splitEditorCommand apostrophe on Windows: %v", err)
		}
		if len(winParts) != 2 || winParts[0] != `C:\Tools\O'Brien\editor.exe` || winParts[1] != "--wait" {
			t.Fatalf("unexpected Windows apostrophe parts: %#v", winParts)
		}
	}
}

func TestConfigPathJSON(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "custom.toml")
	root := newRootCmd()
	root.SetArgs([]string{"--config", cfgPath, "--json", "config", "path"})
	out, err := captureStdout(t, root.Execute)
	if err != nil {
		t.Fatalf("config path --json: %v", err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("invalid JSON %q: %v", out, err)
	}
	if payload["path"] != cfgPath {
		t.Fatalf("got path %q, want %q", payload["path"], cfgPath)
	}
}

func TestServiceStatusJSON(t *testing.T) {
	root := newRootCmd()
	root.SetArgs([]string{"--json", "service", "status"})
	out, err := captureStdout(t, root.Execute)
	if err != nil {
		t.Fatalf("service status --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("invalid JSON %q: %v", out, err)
	}
	if _, ok := payload["installed"]; !ok {
		t.Fatalf("missing installed field in %s", out)
	}
}

func TestHasLinuxTraySessionEnv(t *testing.T) {
	statMissing := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	statPresent := func(string) (os.FileInfo, error) { return nil, nil }
	envMap := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	if !hasLinuxTraySessionEnv(envMap(map[string]string{
		"DISPLAY":                  ":0",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus",
	}), statMissing) {
		t.Fatal("expected X11 + DBUS_SESSION_BUS_ADDRESS to report tray session available")
	}

	if !hasLinuxTraySessionEnv(envMap(map[string]string{
		"WAYLAND_DISPLAY": "wayland-0",
		"XDG_RUNTIME_DIR": "/run/user/1000",
	}), statPresent) {
		t.Fatal("expected Wayland + XDG_RUNTIME_DIR/bus to report tray session available")
	}

	if hasLinuxTraySessionEnv(envMap(map[string]string{
		"XDG_RUNTIME_DIR": "/run/user/1000",
	}), statPresent) {
		t.Fatal("expected headless session without DISPLAY/WAYLAND_DISPLAY to return false")
	}

	if hasLinuxTraySessionEnv(envMap(map[string]string{
		"DISPLAY": ":0",
	}), statMissing) {
		t.Fatal("expected DISPLAY without D-Bus session bus to return false")
	}
}
