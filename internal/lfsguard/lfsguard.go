package lfsguard

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const lfsRuleSuffix = "filter=lfs diff=lfs merge=lfs -text"

const (
	// PolicyBlock rejects sync when any file exceeds MaxFileMB.
	PolicyBlock = "block"
	// PolicySkip skips oversized files and continues tracking remaining files.
	PolicySkip = "skip"
)

// FileTooLargeError is returned when a file exceeds MaxFileMB under PolicyBlock.
type FileTooLargeError struct {
	Path      string
	SizeBytes int64
	LimitMB   int
}

func (e *FileTooLargeError) Error() string {
	sizeMB := float64(e.SizeBytes) / (1024 * 1024)
	return fmt.Sprintf("file %q is %.1f MB (exceeds max_file_mb=%d)", e.Path, sizeMB, e.LimitMB)
}

// Options controls hybrid auto-LFS detection and guardrails.
type Options struct {
	ThresholdMB     int
	MaxFileMB       int
	OversizedPolicy string
	AutoLFS         *bool
	DryRun          bool
	Extensions      []string
	IgnoreGlobs     []string
}

// Outcome reports changes made to .gitattributes and any skipped oversized files.
type Outcome struct {
	AttributesUpdated bool
	AddedRules        []string
	TrackedFiles      []string
	SkippedOversized  []string
}

// InspectAndTrack validates file sizes against MaxFileMB and updates .gitattributes
// for matching binary extensions and oversized non-binary files.
func InspectAndTrack(repoDir string, relPaths []string, opts Options) (Outcome, error) {
	policy := strings.ToLower(strings.TrimSpace(opts.OversizedPolicy))
	if policy == "" {
		policy = PolicyBlock
	}
	autoLFS := opts.AutoLFS == nil || *opts.AutoLFS

	extSet := make(map[string]struct{}, len(opts.Extensions))
	for _, ext := range opts.Extensions {
		e := strings.ToLower(strings.TrimSpace(ext))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		extSet[e] = struct{}{}
	}

	maxBytes := int64(opts.MaxFileMB) * 1024 * 1024
	thresholdBytes := int64(opts.ThresholdMB) * 1024 * 1024

	type candidate struct {
		relPath string
		pattern string
	}
	var candidates []candidate
	var skippedOversized []string

	for _, raw := range relPaths {
		rel := strings.TrimPrefix(filepath.ToSlash(raw), "./")
		if rel == "" || rel == ".gitattributes" || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		base := path.Base(rel)
		if matchesAnyGlob(base, opts.IgnoreGlobs) {
			continue
		}

		fullPath := filepath.Join(repoDir, filepath.FromSlash(rel))
		info, err := os.Stat(fullPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Outcome{}, fmt.Errorf("stat %s: %w", rel, err)
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			continue
		}

		if maxBytes > 0 && info.Size() > maxBytes {
			if policy == PolicySkip {
				skippedOversized = append(skippedOversized, rel)
				continue
			}
			return Outcome{}, &FileTooLargeError{
				Path:      rel,
				SizeBytes: info.Size(),
				LimitMB:   opts.MaxFileMB,
			}
		}

		if !autoLFS {
			continue
		}

		ext := strings.ToLower(path.Ext(base))
		if _, isBin := extSet[ext]; isBin {
			candidates = append(candidates, candidate{
				relPath: rel,
				pattern: "*" + ext,
			})
			continue
		}
		if thresholdBytes > 0 && info.Size() > thresholdBytes {
			candidates = append(candidates, candidate{
				relPath: rel,
				pattern: escapeGitAttributesPattern(rel),
			})
		}
	}

	if len(candidates) == 0 {
		return Outcome{SkippedOversized: skippedOversized}, nil
	}

	attrPath := filepath.Join(repoDir, ".gitattributes")
	existingRaw, err := os.ReadFile(attrPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Outcome{}, fmt.Errorf("read .gitattributes: %w", err)
	}

	existingPatterns := parseLFSPatterns(string(existingRaw))
	var toAppend []string
	var tracked []string

	for _, c := range candidates {
		if _, ok := existingPatterns[c.pattern]; ok {
			continue
		}
		existingPatterns[c.pattern] = struct{}{}
		rule := c.pattern + " " + lfsRuleSuffix
		toAppend = append(toAppend, rule)
		tracked = append(tracked, c.relPath)
	}

	if len(toAppend) == 0 {
		return Outcome{SkippedOversized: skippedOversized}, nil
	}

	if opts.DryRun {
		return Outcome{
			AttributesUpdated: false,
			AddedRules:        toAppend,
			TrackedFiles:      tracked,
			SkippedOversized:  skippedOversized,
		}, nil
	}

	var b strings.Builder
	b.Write(existingRaw)
	if len(existingRaw) > 0 && !strings.HasSuffix(string(existingRaw), "\n") {
		b.WriteByte('\n')
	}
	for _, rule := range toAppend {
		b.WriteString(rule)
		b.WriteByte('\n')
	}

	tmp := attrPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return Outcome{}, fmt.Errorf("write temp .gitattributes: %w", err)
	}
	if err := os.Rename(tmp, attrPath); err != nil {
		_ = os.Remove(tmp)
		return Outcome{}, fmt.Errorf("replace .gitattributes: %w", err)
	}

	return Outcome{
		AttributesUpdated: true,
		AddedRules:        toAppend,
		TrackedFiles:      tracked,
		SkippedOversized:  skippedOversized,
	}, nil
}

func matchesAnyGlob(name string, globs []string) bool {
	for _, g := range globs {
		if ok, err := filepath.Match(g, name); err == nil && ok {
			return true
		}
	}
	return false
}

func escapeGitAttributesPattern(rel string) string {
	return strings.ReplaceAll(rel, " ", "[[:space:]]")
}

func parseLFSPatterns(content string) map[string]struct{} {
	patterns := make(map[string]struct{})
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "filter=lfs") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 {
			patterns[fields[0]] = struct{}{}
		}
	}
	return patterns
}
