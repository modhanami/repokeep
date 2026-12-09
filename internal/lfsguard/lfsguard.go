package lfsguard

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/modhanami/repokeep/internal/config"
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
	// CheckFilterAttr optionally inspects effective git filter attributes (via `git check-attr filter`).
	CheckFilterAttr func(relPaths []string) (map[string]string, error)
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
		if config.MatchesAnyIgnoreGlob(rel, opts.IgnoreGlobs) {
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

		rawExt := path.Ext(base)
		ext := strings.ToLower(rawExt)
		if _, isBin := extSet[ext]; isBin {
			candidates = append(candidates, candidate{
				relPath: rel,
				pattern: "*" + rawExt,
			})
			continue
		}
		if thresholdBytes > 0 && info.Size() > thresholdBytes {
			pat, err := escapeGitAttributesPattern(rel)
			if err != nil {
				return Outcome{}, fmt.Errorf("encode .gitattributes pattern for %q: %w", rel, err)
			}
			candidates = append(candidates, candidate{
				relPath: rel,
				pattern: pat,
			})
		}
	}

	if len(candidates) == 0 {
		return Outcome{SkippedOversized: skippedOversized}, nil
	}

	// If git check-attr is available, skip candidates already covered by any .gitattributes or info/attributes.
	var alreadyLFS map[string]string
	if opts.CheckFilterAttr != nil {
		candPaths := make([]string, len(candidates))
		for i, c := range candidates {
			candPaths[i] = c.relPath
		}
		attrs, err := opts.CheckFilterAttr(candPaths)
		if err != nil {
			return Outcome{}, fmt.Errorf("check gitattributes filter: %w", err)
		}
		alreadyLFS = attrs
	}

	attrPath := filepath.Join(repoDir, ".gitattributes")
	existingRaw, err := os.ReadFile(attrPath)
	existingExisted := true
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return Outcome{}, fmt.Errorf("read .gitattributes: %w", err)
		}
		existingExisted = false
	}

	existingPatterns := parseLFSPatterns(string(existingRaw))
	addedPatterns := make(map[string]struct{})
	var toAppend []string
	var tracked []string

	for _, c := range candidates {
		if alreadyLFS != nil {
			if alreadyLFS[c.relPath] == "lfs" {
				continue
			}
			// Do not let textual matching skip a candidate when Git reports filter != lfs.
		} else if _, ok := existingPatterns[c.pattern]; ok {
			continue
		}
		if _, ok := existingPatterns[c.pattern]; ok && alreadyLFS != nil && alreadyLFS[c.relPath] != "lfs" {
			return Outcome{}, fmt.Errorf(".gitattributes contains %q, but effective Git filter for %q is %q (not lfs)", c.pattern, c.relPath, alreadyLFS[c.relPath])
		}
		tracked = append(tracked, c.relPath)
		if _, ok := addedPatterns[c.pattern]; ok {
			continue
		}
		addedPatterns[c.pattern] = struct{}{}
		rule := c.pattern + " " + lfsRuleSuffix
		toAppend = append(toAppend, rule)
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

	mode := os.FileMode(0o644)
	if info, statErr := os.Lstat(attrPath); statErr == nil && info.Mode().IsRegular() {
		mode = info.Mode().Perm()
	}

	writeAttrFile := func(content []byte) error {
		tmpFile, err := os.CreateTemp(repoDir, ".gitattributes.tmp-*")
		if err != nil {
			return fmt.Errorf("create temp .gitattributes: %w", err)
		}
		tmpName := tmpFile.Name()
		cleanupTmp := func(origErr error) error {
			if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return errors.Join(origErr, fmt.Errorf("cleanup temp .gitattributes %s: %w", tmpName, rmErr))
			}
			return origErr
		}
		if err := tmpFile.Chmod(mode); err != nil {
			_ = tmpFile.Close()
			return cleanupTmp(fmt.Errorf("chmod temp .gitattributes: %w", err))
		}
		if _, err := tmpFile.Write(content); err != nil {
			_ = tmpFile.Close()
			return cleanupTmp(fmt.Errorf("write temp .gitattributes: %w", err))
		}
		if err := tmpFile.Sync(); err != nil {
			_ = tmpFile.Close()
			return cleanupTmp(fmt.Errorf("sync temp .gitattributes: %w", err))
		}
		if err := tmpFile.Close(); err != nil {
			return cleanupTmp(fmt.Errorf("close temp .gitattributes: %w", err))
		}
		if err := os.Rename(tmpName, attrPath); err != nil {
			return cleanupTmp(fmt.Errorf("replace .gitattributes: %w", err))
		}
		return nil
	}

	rollbackAttr := func(origErr error) error {
		if existingExisted {
			if rbErr := writeAttrFile(existingRaw); rbErr != nil {
				return errors.Join(origErr, fmt.Errorf("restore .gitattributes: %w", rbErr))
			}
			return origErr
		}
		if rmErr := os.Remove(attrPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(origErr, fmt.Errorf("remove unverified .gitattributes: %w", rmErr))
		}
		return origErr
	}

	if err := writeAttrFile([]byte(b.String())); err != nil {
		return Outcome{}, err
	}

	if opts.CheckFilterAttr != nil && len(tracked) > 0 {
		verified, err := opts.CheckFilterAttr(tracked)
		if err != nil {
			return Outcome{}, rollbackAttr(fmt.Errorf("verify .gitattributes filter: %w", err))
		}
		for _, rel := range tracked {
			if verified[rel] != "lfs" {
				return Outcome{}, rollbackAttr(fmt.Errorf("generated .gitattributes rule did not activate filter=lfs for %q (got %q)", rel, verified[rel]))
			}
		}
	}

	return Outcome{
		AttributesUpdated: true,
		AddedRules:        toAppend,
		TrackedFiles:      tracked,
		SkippedOversized:  skippedOversized,
	}, nil
}

func escapeGitAttributesPattern(rel string) (string, error) {
	if strings.ContainsAny(rel, "\r\n") {
		return "", errors.New("filename contains newline")
	}
	var b strings.Builder
	b.Grow(len(rel) + 8)
	anchoredRoot := !strings.Contains(rel, "/")
	if anchoredRoot {
		b.WriteByte('/')
	}
	for i := 0; i < len(rel); i++ {
		ch := rel[i]
		if !anchoredRoot && i == 0 && (ch == '#' || ch == '!' || ch == '"') {
			b.WriteByte('\\')
			b.WriteByte(ch)
			continue
		}
		switch ch {
		case '\\', '*', '?', '[', ']':
			b.WriteByte('\\')
			b.WriteByte(ch)
		case ' ', '\t':
			b.WriteString("[[:space:]]")
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), nil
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
