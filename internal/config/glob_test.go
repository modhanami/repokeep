package config

import (
	"strings"
	"testing"
)

func TestMatchIgnoreGlob(t *testing.T) {
	cases := []struct {
		rel     string
		pattern string
		want    bool
	}{
		{"root.tmp", "*.tmp", true},
		{"sub/a.tmp", "*.tmp", true},
		{"sub/a.txt", "*.tmp", false},
		{"nested/debug.dat", "nested/*.dat", true},
		{"debug.dat", "nested/*.dat", false},
		{"nested/deep/debug.dat", "nested/*.dat", false},
		{"nested/deep/debug.dat", "nested/**/*.dat", true},
		{"nested/debug.dat", "nested/**/*.dat", true},
		{"a/b/c/file.log", "**/file.log", true},
		{"file.log", "**/file.log", true},
		{"nested/debug.dat", `nested\*.dat`, true},
		{"nested/debug.dat", "./nested/*.dat", true},
		{"nested/apple.txt", "nested/[!a]*.txt", false},
		{"nested/berry.txt", "nested/[!a]*.txt", true},
		{"nested/apple.txt", "[!a]*.txt", false},
		{"nested/berry.txt", "[!a]*.txt", true},
		{"!notes.txt", "[[!]*.txt", true},
		{"[notes.txt", "[[!]*.txt", true},
		{"^notes.txt", "[[!]*.txt", false},
		{"]notes.txt", "[!]]*.txt", false},
		{"anotes.txt", "[!]]*.txt", true},
		{"!a.txt", "[]!][!a]*.txt", false},
		{"!b.txt", "[]!][!a]*.txt", true},
		{"!notes.txt", "[]!]*.txt", true},
		{"]notes.txt", "[]!]*.txt", true},
		{"anotes.txt", "[]!]*.txt", false},
		{strings.Repeat("a/", 25) + "b", strings.Repeat("**/a/", 8) + "z", false},
		{"nested/debug.dat", "", false},
	}
	for _, tc := range cases {
		if got := MatchIgnoreGlob(tc.rel, tc.pattern); got != tc.want {
			t.Errorf("MatchIgnoreGlob(%q, %q) = %v, want %v", tc.rel, tc.pattern, got, tc.want)
		}
	}
}
