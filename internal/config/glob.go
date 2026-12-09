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
// supporting '**' multi-segment wildcards as well as Git glob syntax (including [!...] negation).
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
		ok, err := path.Match(translateGitBracketNegation(g), path.Base(rel))
		return err == nil && ok
	}

	patSegs := strings.Split(g, "/")
	for i := range patSegs {
		if patSegs[i] != "**" {
			patSegs[i] = translateGitBracketNegation(patSegs[i])
		}
	}
	return matchPathSegments(patSegs, strings.Split(rel, "/"))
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

// translateGitBracketNegation converts Git glob character-class negation '[!...]'
// into Go path.Match negation '[^...]' only at character-class opening.
func translateGitBracketNegation(seg string) string {
	if !strings.ContainsRune(seg, '[') {
		return seg
	}
	var b strings.Builder
	b.Grow(len(seg))
	inClass := false
	classItems := 0
	for i := 0; i < len(seg); i++ {
		if seg[i] == '\\' && i+1 < len(seg) {
			b.WriteByte(seg[i])
			b.WriteByte(seg[i+1])
			if inClass {
				classItems++
			}
			i++
			continue
		}
		if !inClass {
			if seg[i] == '[' {
				inClass = true
				classItems = 0
				b.WriteByte('[')
				if i+1 < len(seg) && (seg[i+1] == '!' || seg[i+1] == '^') {
					b.WriteByte('^')
					i++
				}
				continue
			}
			b.WriteByte(seg[i])
			continue
		}
		if seg[i] == ']' && classItems > 0 {
			inClass = false
			b.WriteByte(']')
			continue
		}
		if seg[i] == ']' && classItems == 0 {
			// Go's path.Match closes [...] on the first unescaped ']'; escape literal leading ']'.
			b.WriteString(`\]`)
			classItems++
			continue
		}
		classItems++
		b.WriteByte(seg[i])
	}
	return b.String()
}

func matchPathSegments(patSegs, pathSegs []string) bool {
	pLen := len(patSegs)
	sLen := len(pathSegs)
	memo := make([]int8, (pLen+1)*(sLen+1))

	var rec func(pi, si int) bool
	rec = func(pi, si int) bool {
		idx := pi*(sLen+1) + si
		if v := memo[idx]; v != 0 {
			return v == 1
		}
		var res bool
		switch {
		case pi == pLen:
			res = si == sLen
		case patSegs[pi] == "**":
			next := pi + 1
			for next < pLen && patSegs[next] == "**" {
				next++
			}
			if next == pLen {
				res = true
			} else {
				for i := si; i <= sLen; i++ {
					if rec(next, i) {
						res = true
						break
					}
				}
			}
		case si < sLen:
			ok, err := path.Match(patSegs[pi], pathSegs[si])
			if err == nil && ok {
				res = rec(pi+1, si+1)
			}
		}
		if res {
			memo[idx] = 1
		} else {
			memo[idx] = -1
		}
		return res
	}
	return rec(0, 0)
}
