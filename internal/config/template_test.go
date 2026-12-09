package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateCommitMessageTemplate(t *testing.T) {
	valid := []string{
		DefaultCommitMessageTemplate,
		"chore({{repo}}): {{summary}} [skip ci]",
		"docs({{date}} {{time}}): {{count}} file(s) on {{host}}/{{branch}} — {{files}}",
		"sync {{timestamp}}",
	}
	for _, tpl := range valid {
		if err := ValidateCommitMessageTemplate(tpl); err != nil {
			t.Errorf("expected valid template %q, got error: %v", tpl, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"line 1\nline 2",
		"sync({{unknown}}): update",
		"sync({{host): update",
		"sync(host}}): update",
	}
	for _, tpl := range invalid {
		if err := ValidateCommitMessageTemplate(tpl); err == nil {
			t.Errorf("expected error for invalid template %q, got nil", tpl)
		}
	}
}

func TestRenderCommitMessage(t *testing.T) {
	now := time.Date(2026, 12, 8, 19, 55, 10, 0, time.UTC)
	data := CommitTemplateData{
		Host:   "work-pc",
		Repo:   "notes",
		Branch: "main",
		Files:  []string{"a.md", "b.md", "c.md", "d.md"},
		Now:    now,
	}

	gotDefault := RenderCommitMessage("", data)
	wantDefault := "sync(work-pc): 4 files (a.md, b.md, c.md, +1)"
	if gotDefault != wantDefault {
		t.Fatalf("default render mismatch:\n got: %q\nwant: %q", gotDefault, wantDefault)
	}

	tpl := "chore({{repo}}/{{branch}}): {{count}} files ({{files}}) on {{host}} at {{date}} {{time}} [skip ci]"
	got := RenderCommitMessage(tpl, data)
	want := "chore(notes/main): 4 files (a.md, b.md, c.md, +1) on work-pc at 2026-12-08 19:55:10 [skip ci]"
	if got != want {
		t.Fatalf("custom render mismatch:\n got: %q\nwant: %q", got, want)
	}

	// Single file uses singular "file".
	gotOne := RenderCommitMessage(DefaultCommitMessageTemplate, CommitTemplateData{
		Host:  "mac",
		Files: []string{"only.md"},
		Now:   now,
	})
	if gotOne != "sync(mac): 1 file (only.md)" {
		t.Fatalf("unexpected singular render: %q", gotOne)
	}

	// Deep nested paths fall back to basenames and respect character budget.
	deep := RenderCommitMessage(DefaultCommitMessageTemplate, CommitTemplateData{
		Host: "work-pc",
		Files: []string{
			"projects/2026/q4/analytics/queries/revenue_breakdown_v2.sql",
			"projects/2026/q4/analytics/queries/cohort_retention_daily.sql",
			"projects/2026/q4/analytics/queries/funnel_conversion.sql",
		},
		Now: now,
	})
	wantDeep := "sync(work-pc): 3 files (revenue_breakdown_v2.sql, +2)"
	if deep != wantDeep {
		t.Fatalf("deep paths render mismatch:\n got: %q\nwant: %q", deep, wantDeep)
	}

	// High-churn (>10 files) inside one top folder summarizes by folder.
	bulkSameDir := make([]string, 15)
	for i := range bulkSameDir {
		bulkSameDir[i] = "queries/q.sql"
	}
	gotBulkDir := RenderCommitMessage(DefaultCommitMessageTemplate, CommitTemplateData{
		Host:  "work-pc",
		Files: bulkSameDir,
		Now:   now,
	})
	if gotBulkDir != "sync(work-pc): 15 files in queries/" {
		t.Fatalf("bulk same-dir render mismatch: %q", gotBulkDir)
	}

	// High-churn (>10 files) across multiple folders summarizes by count only.
	bulkMixed := append([]string{"notes/a.md"}, bulkSameDir...)
	gotBulkMixed := RenderCommitMessage(DefaultCommitMessageTemplate, CommitTemplateData{
		Host:  "work-pc",
		Files: bulkMixed,
		Now:   now,
	})
	if gotBulkMixed != "sync(work-pc): 16 files" {
		t.Fatalf("bulk mixed render mismatch: %q", gotBulkMixed)
	}
}

func TestConfigNewKeysRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	repoPath := filepath.Join(tmp, "notes")

	cfg := DefaultConfig()
	if err := cfg.AddRepo(RepoConfig{Name: "notes", Path: repoPath, Branch: "main", Remote: "origin"}); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}

	if err := SetValue(&cfg, "", "sync_mode", "push_only"); err != nil {
		t.Fatalf("set global sync_mode: %v", err)
	}
	if err := SetValue(&cfg, "", "commit_message_template", "chore({{repo}}): {{summary}} [skip ci]"); err != nil {
		t.Fatalf("set global template: %v", err)
	}
	if err := SetValue(&cfg, "notes", "sync_mode", "pull_only"); err != nil {
		t.Fatalf("set repo sync_mode: %v", err)
	}
	if err := SetValue(&cfg, "notes", "pre_commit_hook", "echo pre"); err != nil {
		t.Fatalf("set pre_commit_hook: %v", err)
	}
	if err := SetValue(&cfg, "notes", "post_pull_hook", "echo post"); err != nil {
		t.Fatalf("set post_pull_hook: %v", err)
	}

	if err := SetValue(&cfg, "notes", "sync_mode", "bogus"); err == nil || !strings.Contains(err.Error(), "sync_mode") {
		t.Fatalf("expected invalid sync_mode error, got: %v", err)
	}

	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reloaded.SyncMode != SyncModePushOnly {
		t.Fatalf("reloaded global sync_mode = %q, want %q", reloaded.SyncMode, SyncModePushOnly)
	}
	if reloaded.CommitMessageTemplate != "chore({{repo}}): {{summary}} [skip ci]" {
		t.Fatalf("reloaded global template = %q", reloaded.CommitMessageTemplate)
	}
	if len(reloaded.Repos) != 1 || reloaded.Repos[0].PreCommitHook != "echo pre" || reloaded.Repos[0].PostPullHook != "echo post" {
		t.Fatalf("reloaded repo hooks mismatch: %+v", reloaded.Repos)
	}

	val, isSet, err := GetValue(reloaded, "notes", "sync_mode")
	if err != nil || !isSet || val != SyncModePullOnly {
		t.Fatalf("expected repo sync_mode=pull_only, got val=%v isSet=%v err=%v", val, isSet, err)
	}

	if err := ResetValue(&reloaded, "notes", "sync_mode"); err != nil {
		t.Fatalf("reset repo sync_mode: %v", err)
	}
	val, isSet, err = GetValue(reloaded, "notes", "sync_mode")
	if err != nil || isSet || val != SyncModePushOnly {
		t.Fatalf("expected inherited sync_mode=push_only, got val=%v isSet=%v err=%v", val, isSet, err)
	}
}
