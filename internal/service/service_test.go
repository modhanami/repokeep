package service

import (
	"strings"
	"testing"
)

func TestLaunchdJobMatchesTarget(t *testing.T) {
	defCfg := "/Users/alice/.config/repokeep/config.toml"
	altCfg := "/Users/alice/.config/repokeep/work.toml"

	t.Run("matches exact live PID", func(t *testing.T) {
		out := "pid = 4242\n"
		if !launchdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected exact PID match to return true")
		}
	})

	t.Run("KeepAlive replacement PID matches explicit --config", func(t *testing.T) {
		out := `
	pid = 9999
	arguments = {
		/usr/local/bin/repokeep
		daemon
		--config
		/Users/alice/.config/repokeep/work.toml
	}
`
		if !launchdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected replacement PID with matching --config to return true")
		}
		if launchdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected replacement PID for work.toml NOT to match default config")
		}
	})

	t.Run("idle or KeepAlive replacement job matches default config when --config absent", func(t *testing.T) {
		out := `
	state = waiting
	arguments = {
		/usr/local/bin/repokeep
		daemon
	}
`
		if !launchdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected default-config launchd job to match default configPath")
		}
		if launchdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected default-config launchd job NOT to match custom configPath")
		}
	})

	t.Run("matches REPOKEEP_CONFIG environment override", func(t *testing.T) {
		out := `
	pid = 8888
	arguments = {
		/usr/local/bin/repokeep
		daemon
	}
	environment = {
		PATH => /usr/bin
		REPOKEEP_CONFIG => /Users/alice/.config/repokeep/work.toml
	}
`
		if !launchdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected REPOKEEP_CONFIG match to return true")
		}
		if launchdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected REPOKEEP_CONFIG job for work.toml NOT to match default config")
		}
	})

	t.Run("matches inherited environment REPOKEEP_CONFIG and gives environment precedence", func(t *testing.T) {
		inhOnly := `
	pid = 8888
	arguments = {
		/usr/local/bin/repokeep
		daemon
	}
	inherited environment = {
		REPOKEEP_CONFIG => /Users/alice/.config/repokeep/work.toml
	}
`
		if !launchdJobMatchesTarget(inhOnly, 4242, altCfg, defCfg, false) {
			t.Fatal("expected inherited REPOKEEP_CONFIG match to return true")
		}
		if launchdJobMatchesTarget(inhOnly, 4242, defCfg, defCfg, true) {
			t.Fatal("expected inherited REPOKEEP_CONFIG job NOT to fall back to default config")
		}

		// Job environment takes precedence over inherited environment regardless of block order.
		inhFirst := `
	pid = 8888
	arguments = {
		/usr/local/bin/repokeep
		daemon
	}
	inherited environment = {
		REPOKEEP_CONFIG => /Users/alice/.config/repokeep/config.toml
	}
	environment = {
		REPOKEEP_CONFIG => /Users/alice/.config/repokeep/work.toml
	}
`
		if !launchdJobMatchesTarget(inhFirst, 4242, altCfg, defCfg, false) {
			t.Fatal("expected job environment to override inherited environment regardless of order")
		}
		if launchdJobMatchesTarget(inhFirst, 4242, defCfg, defCfg, true) {
			t.Fatal("expected job environment precedence to reject inherited default config")
		}

		emptyOverride := `
	pid = 8888
	arguments = {
		/usr/local/bin/repokeep
		daemon
	}
	inherited environment = {
		REPOKEEP_CONFIG => /Users/alice/.config/repokeep/work.toml
	}
	environment = {
		REPOKEEP_CONFIG => ""
	}
`
		if !launchdJobMatchesTarget(emptyOverride, 4242, defCfg, defCfg, false) {
			t.Fatal("expected empty job-level REPOKEEP_CONFIG to resolve to default config")
		}
		if launchdJobMatchesTarget(emptyOverride, 4242, altCfg, defCfg, true) {
			t.Fatal("expected empty job-level REPOKEEP_CONFIG not to fall through to inherited work.toml")
		}
	})

	t.Run("falls back to preConfirmed when arguments block omitted", func(t *testing.T) {
		out := "pid = 7777\nstate = running\n"
		if !launchdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected preConfirmed=true fallback when arguments are unavailable")
		}
		if launchdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected preConfirmed=false when PID mismatches and arguments are unavailable")
		}
	})
}

func TestRenderSystemdUnit(t *testing.T) {
	t.Run("default config", func(t *testing.T) {
		unit, err := renderSystemdUnit("/usr/local/bin/repokeep", "", "/usr/local/bin:/usr/bin")
		if err != nil {
			t.Fatalf("renderSystemdUnit: %v", err)
		}
		if !strings.Contains(unit, `ExecStart="/usr/local/bin/repokeep" daemon`+"\n") {
			t.Fatalf("unexpected ExecStart in unit:\n%s", unit)
		}
		if !strings.Contains(unit, `Environment="PATH=/usr/local/bin:/usr/bin"`+"\n") {
			t.Fatalf("unexpected Environment in unit:\n%s", unit)
		}
		if !strings.Contains(unit, "Restart=on-failure\n") {
			t.Fatalf("expected Restart=on-failure in unit:\n%s", unit)
		}
	})

	t.Run("escapes spaces quotes and percent specifiers", func(t *testing.T) {
		unit, err := renderSystemdUnit(`/home/alice/my bin/repokeep`, `/home/alice/100% "work"/config.toml`, `/usr/bin`)
		if err != nil {
			t.Fatalf("renderSystemdUnit: %v", err)
		}
		want := `ExecStart="/home/alice/my bin/repokeep" daemon --config "/home/alice/100%% \"work\"/config.toml"`
		if !strings.Contains(unit, want) {
			t.Fatalf("expected %q in unit:\n%s", want, unit)
		}
	})

	t.Run("rejects newlines and empty binary", func(t *testing.T) {
		if _, err := renderSystemdUnit("", "", "/usr/bin"); err == nil {
			t.Fatal("expected error for empty binary path")
		}
		if _, err := renderSystemdUnit("/usr/bin/repokeep\nExecStart=/bin/sh", "", "/usr/bin"); err == nil {
			t.Fatal("expected error for newline in binary path")
		}
		if _, err := renderSystemdUnit("/usr/bin/repokeep", "/tmp/a\nb.toml", "/usr/bin"); err == nil {
			t.Fatal("expected error for newline in config path")
		}
	})
}

func TestBuildLinuxServicePATH(t *testing.T) {
	got := buildLinuxServicePATH("/custom/bin:/usr/bin:/custom/bin", "/home/alice")
	if !strings.HasPrefix(got, "/custom/bin:/usr/bin:") {
		t.Fatalf("expected existing PATH entries preserved in order, got %q", got)
	}
	for _, want := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		if !strings.Contains(":"+got+":", ":"+want+":") {
			t.Fatalf("expected %q in %q", want, got)
		}
	}
	if !strings.Contains(got, ".local") {
		t.Fatalf("expected ~/.local/bin entry in %q", got)
	}
}

func TestSystemdJobMatchesTarget(t *testing.T) {
	defCfg := "/home/alice/.config/repokeep/config.toml"
	altCfg := "/home/alice/.config/repokeep/work.toml"

	t.Run("matches exact live PID", func(t *testing.T) {
		out := "LoadState=loaded\nActiveState=active\nMainPID=4242\n"
		if !systemdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected exact PID match to return true")
		}
	})

	t.Run("matches explicit --config in ExecStart", func(t *testing.T) {
		out := "MainPID=9999\nExecStart={ path=/usr/local/bin/repokeep ; argv[]=/usr/local/bin/repokeep daemon --config /home/alice/.config/repokeep/work.toml ; ignore_errors=no }\n"
		if !systemdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected matching --config in ExecStart to return true")
		}
		if systemdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected work.toml unit NOT to match default config")
		}
	})

	t.Run("matches default config when --config absent", func(t *testing.T) {
		out := "MainPID=0\nExecStart={ path=/usr/local/bin/repokeep ; argv[]=/usr/local/bin/repokeep daemon ; ignore_errors=no }\n"
		if !systemdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected default-config unit to match default configPath")
		}
		if systemdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected default-config unit NOT to match custom configPath")
		}
	})

	t.Run("matches REPOKEEP_CONFIG in Environment", func(t *testing.T) {
		out := "MainPID=8888\nExecStart={ path=/usr/local/bin/repokeep ; argv[]=/usr/local/bin/repokeep daemon ; ignore_errors=no }\nEnvironment=PATH=/usr/bin REPOKEEP_CONFIG=/home/alice/.config/repokeep/work.toml\n"
		if !systemdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected REPOKEEP_CONFIG match to return true")
		}
		if systemdJobMatchesTarget(out, 4242, defCfg, defCfg, true) {
			t.Fatal("expected REPOKEEP_CONFIG work.toml NOT to match default config")
		}
	})

	t.Run("falls back to preConfirmed when ExecStart omitted", func(t *testing.T) {
		out := "MainPID=7777\nActiveState=active\n"
		if !systemdJobMatchesTarget(out, 4242, altCfg, defCfg, true) {
			t.Fatal("expected preConfirmed=true fallback")
		}
		if systemdJobMatchesTarget(out, 4242, altCfg, defCfg, false) {
			t.Fatal("expected preConfirmed=false when PID mismatches and ExecStart omitted")
		}
	})
}
