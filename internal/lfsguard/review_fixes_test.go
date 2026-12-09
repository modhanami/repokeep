package lfsguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewFixesLFSGuard(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	big := strings.Repeat("x", 1200*1024)
	if err := os.WriteFile(filepath.Join(dir, "assets", "data[1].csv"), []byte(big), 0o644); err != nil {
		t.Fatalf("write data[1].csv: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "#notes.csv"), []byte(big), 0o644); err != nil {
		t.Fatalf("write #notes.csv: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", "debug.dat"), []byte(big), 0o644); err != nil {
		t.Fatalf("write nested/debug.dat: %v", err)
	}

	out, err := InspectAndTrack(dir, []string{"assets/data[1].csv", "#notes.csv", "nested/debug.dat"}, Options{
		ThresholdMB: 1,
		MaxFileMB:   10,
		IgnoreGlobs: []string{"nested/*.dat"},
	})
	if err != nil {
		t.Fatalf("InspectAndTrack: %v", err)
	}
	if !out.AttributesUpdated {
		t.Fatal("expected AttributesUpdated=true")
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	if err != nil {
		t.Fatalf("read .gitattributes: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, `assets/data\[1\].csv `) {
		t.Fatalf("expected escaped brackets in .gitattributes, got:\n%s", content)
	}
	if !strings.Contains(content, `/#notes.csv `) {
		t.Fatalf("expected root-anchored /#notes.csv in .gitattributes, got:\n%s", content)
	}
	if strings.Contains(content, "debug.dat") {
		t.Fatalf("nested-ignored file should not be tracked in .gitattributes:\n%s", content)
	}
}
