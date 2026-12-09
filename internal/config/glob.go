package config

import (
	"path"
	"path/filepath"
	"strings"
)

// NormalizeIgnoreGlob converts an ignore glob into slash-separated form with
// leading "./" and "/" removed. Empty or whitespace-only patterns return "".
func NormalizeIgnoreGlob(pattern string) string {
	g := strings.TrimSpace(pattern)
	if g == "" {
		return ""
	}
	g = strings.ReplaceAll(g, "\\", "/")
	for strings.HasPrefix(g, "./") {
		g = strings.TrimPrefix(g, "./")
	}
	g = strings.TrimPrefix(g, "/")
	return g
}

// MatchIgnoreGlob checks whether a repository-relative path matches an ignore glob.
// Patterns without '/' match against the path basename (at any depth).
// Patterns with '/' match against the full slash-separated repo-relative path,
// supporting '**' multi-segment wildcards as well as standard path.Match syntax.
func MatchIgnoreGlob(relPath, pattern string) bool {
	g := NormalizeIgnoreGlob(pattern)
	if g == "" {
		return false
	}
	rel := filepath.ToSlash(relPath)
	for strings.HasPrefix(rel, "./") {
		rel = strings.TrimPrefix(rel, "./")
	}
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return false
	}

	if !strings.Contains(g, "/") {
		ok, err := path.Match(g, path.Base(rel))
		return err == nil && ok
	}

	return matchPathSegments(strings.Split(g, "/"), strings.Split(rel, "/"))
}

// MatchesAnyIgnoreGlob returns true if relPath matches any pattern in globs.
func MatchesAnyIgnoreGlob(relPath string, globs []string) bool {
	for _, g := range globs {
		if MatchIgnoreGlob(relPath, g) {
			return true
		}
	}
	return false
}

func matchPathSegments(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		// Collapse consecutive "**".
		for len(patSegs) > 1 && patSegs[1] == "**" {
			patSegs = patSegs[1:]
		}
		if len(patSegs) == 1 {
			return true
		}
		// Match zero or more segments.
		for i := 0; i <= len(pathSegs); i++ {
			if matchPathSegments(patSegs[1:], pathSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := path.Match(patSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchPathSegments(patSegs[1:], pathSegs[1:])
}
