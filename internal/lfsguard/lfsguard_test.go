package lfsguard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectAndTrackHybridRules(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}

	// Small binary extension -> tracked by *.png
	if err := os.WriteFile(filepath.Join(assetsDir, "diagram.png"), []byte("pngdata"), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	// Small .csv -> NOT tracked by LFS
	if err := os.WriteFile(filepath.Join(dir, "small.csv"), []byte("a,b\n1,2\n"), 0o644); err != nil {
		t.Fatalf("write small csv: %v", err)
	}
	// Large .csv (> 1 MB) with space in filename -> tracked by exact path
	bigData := bytes.Repeat([]byte("a"), 1024*1024+16)
	if err := os.WriteFile(filepath.Join(assetsDir, "big export.csv"), bigData, 0o644); err != nil {
		t.Fatalf("write big csv: %v", err)
	}
	// Ignored temp file -> skipped
	if err := os.WriteFile(filepath.Join(dir, "draft.tmp"), bigData, 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}

	opts := Options{
		ThresholdMB: 1,
		MaxFileMB:   50,
		Extensions:  []string{".png", ".pdf"},
		IgnoreGlobs: []string{"*.tmp"},
	}

	paths := []string{"assets/diagram.png", "small.csv", "assets/big export.csv", "draft.tmp", "deleted.md"}
	out, err := InspectAndTrack(dir, paths, opts)
	if err != nil {
		t.Fatalf("InspectAndTrack: %v", err)
	}
	if !out.AttributesUpdated {
		t.Fatal("expected .gitattributes to be updated")
	}

	raw, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	if err != nil {
		t.Fatalf("read .gitattributes: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, "*.png filter=lfs diff=lfs merge=lfs -text") {
		t.Fatalf("missing *.png rule in:\n%s", content)
	}
	if !strings.Contains(content, "assets/big[[:space:]]export.csv filter=lfs diff=lfs merge=lfs -text") {
		t.Fatalf("missing exact path rule in:\n%s", content)
	}
	if strings.Contains(content, "small.csv") || strings.Contains(content, "draft.tmp") {
		t.Fatalf("unexpected rule in:\n%s", content)
	}

	// Second run must deduplicate cleanly.
	out2, err := InspectAndTrack(dir, paths, opts)
	if err != nil {
		t.Fatalf("second InspectAndTrack: %v", err)
	}
	if out2.AttributesUpdated {
		t.Fatalf("expected no update on repeat run, got %+v", out2)
	}
}

func TestInspectAndTrackBlocksOverMaxFileMB(t *testing.T) {
	dir := t.TempDir()
	// Use MaxFileMB = 2 so test stays fast and light on disk.
	oversized := bytes.Repeat([]byte("x"), 2*1024*1024+10)
	if err := os.WriteFile(filepath.Join(dir, "huge.bin"), oversized, 0o644); err != nil {
		t.Fatalf("write huge.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), []byte("png"), 0o644); err != nil {
		t.Fatalf("write pic.png: %v", err)
	}

	opts := Options{
		ThresholdMB: 1,
		MaxFileMB:   2,
		Extensions:  []string{".png"},
	}

	_, err := InspectAndTrack(dir, []string{"pic.png", "huge.bin"}, opts)
	var tooLarge *FileTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("expected FileTooLargeError, got %v", err)
	}
	if tooLarge.Path != "huge.bin" || tooLarge.LimitMB != 2 {
		t.Fatalf("unexpected FileTooLargeError: %+v", tooLarge)
	}

	// .gitattributes must NOT be written when a file exceeds MaxFileMB.
	if _, statErr := os.Stat(filepath.Join(dir, ".gitattributes")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .gitattributes not to be created on blocked run, statErr=%v", statErr)
	}
}

func TestInspectAndTrackSkipOversizedPolicy(t *testing.T) {
	dir := t.TempDir()
	oversized := bytes.Repeat([]byte("x"), 2*1024*1024+10)
	if err := os.WriteFile(filepath.Join(dir, "huge.bin"), oversized, 0o644); err != nil {
		t.Fatalf("write huge.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), []byte("png"), 0o644); err != nil {
		t.Fatalf("write pic.png: %v", err)
	}

	opts := Options{
		ThresholdMB:     1,
		MaxFileMB:       2,
		OversizedPolicy: PolicySkip,
		Extensions:      []string{".png"},
	}

	out, err := InspectAndTrack(dir, []string{"pic.png", "huge.bin"}, opts)
	if err != nil {
		t.Fatalf("expected PolicySkip not to error, got %v", err)
	}
	if len(out.SkippedOversized) != 1 || out.SkippedOversized[0] != "huge.bin" {
		t.Fatalf("expected huge.bin in SkippedOversized, got %+v", out)
	}
	if !out.AttributesUpdated {
		t.Fatalf("expected pic.png to still update .gitattributes under PolicySkip")
	}
}
