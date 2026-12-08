package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRootHelpGroupsCommands(t *testing.T) {
	cmd := newRootCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--help"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("help execute failed: %v", err)
	}

	out := buf.String()
	expectedHeaders := []string{
		"Repositories & Sync:",
		"Observability & Diagnostics:",
		"Configuration & Conflicts:",
		"Daemon, Service & Shell:",
	}
	prevIdx := -1
	for _, header := range expectedHeaders {
		idx := strings.Index(out, header)
		if idx < 0 {
			t.Fatalf("expected group header %q in help output:\n%s", header, out)
		}
		if idx <= prevIdx {
			t.Fatalf("expected group header %q after previous group in help output:\n%s", header, out)
		}
		prevIdx = idx
	}
}
