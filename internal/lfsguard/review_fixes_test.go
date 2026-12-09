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

	t.Run("multiple files sharing new binary extension emit one rule and verify all candidates", func(t *testing.T) {
		binDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(binDir, "a.png"), []byte("png1"), 0o644); err != nil {
			t.Fatalf("write a.png: %v", err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "b.png"), []byte("png2"), 0o644); err != nil {
			t.Fatalf("write b.png: %v", err)
		}
		calls := 0
		var verifiedPaths []string
		res, err := InspectAndTrack(binDir, []string{"a.png", "b.png"}, Options{
			ThresholdMB: 10,
			MaxFileMB:   50,
			Extensions:  []string{".png"},
			CheckFilterAttr: func(paths []string) (map[string]string, error) {
				calls++
				out := make(map[string]string, len(paths))
				if calls == 1 {
					for _, p := range paths {
						out[p] = "unset"
					}
					return out, nil
				}
				verifiedPaths = append([]string(nil), paths...)
				for _, p := range paths {
					out[p] = "lfs"
				}
				return out, nil
			},
		})
		if err != nil {
			t.Fatalf("InspectAndTrack multiple pngs: %v", err)
		}
		if len(res.AddedRules) != 1 || res.AddedRules[0] != "*.png "+lfsRuleSuffix {
			t.Fatalf("unexpected AddedRules: %#v", res.AddedRules)
		}
		if len(verifiedPaths) != 2 {
			t.Fatalf("expected post-write verification of both files, got %#v", verifiedPaths)
		}
	})

	t.Run("existing pattern in .gitattributes with unset effective filter errors", func(t *testing.T) {
		errDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(errDir, ".gitattributes"), []byte("*.png "+lfsRuleSuffix+"\n"), 0o644); err != nil {
			t.Fatalf("write .gitattributes: %v", err)
		}
		if err := os.WriteFile(filepath.Join(errDir, "a.png"), []byte("png"), 0o644); err != nil {
			t.Fatalf("write a.png: %v", err)
		}
		_, err := InspectAndTrack(errDir, []string{"a.png"}, Options{
			ThresholdMB: 10,
			MaxFileMB:   50,
			Extensions:  []string{".png"},
			CheckFilterAttr: func(paths []string) (map[string]string, error) {
				return map[string]string{"a.png": "unset"}, nil
			},
		})
		if err == nil {
			t.Fatal("expected error when .gitattributes pattern exists but effective filter is unset")
		}
	})
}
