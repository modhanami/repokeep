package lfsguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectAndTrackDryRunDoesNotWriteGitAttributes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "diagram.png"), []byte("pngdata"), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}

	out, err := InspectAndTrack(dir, []string{"diagram.png"}, Options{
		ThresholdMB: 1,
		MaxFileMB:   50,
		DryRun:      true,
		Extensions:  []string{".png"},
	})
	if err != nil {
		t.Fatalf("InspectAndTrack dry-run failed: %v", err)
	}
	if out.AttributesUpdated {
		t.Fatalf("expected AttributesUpdated=false in dry-run, got %+v", out)
	}
	if len(out.AddedRules) != 1 || out.AddedRules[0] != "*.png filter=lfs diff=lfs merge=lfs -text" {
		t.Fatalf("expected 1 preview rule, got %+v", out.AddedRules)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".gitattributes")); !os.IsNotExist(statErr) {
		t.Fatalf("expected .gitattributes not to exist after dry-run (err=%v)", statErr)
	}
}
