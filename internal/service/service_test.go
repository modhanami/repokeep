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

	t.Run("escapes spaces quotes percent and dollar in ExecStart args only", func(t *testing.T) {
		unit, err := renderSystemdUnit(
			`/home/alice/rk$test/my bin/repokeep`,
			`/home/alice/100% "${RK_UNSET}"/config.toml`,
			`/opt/$HOME/bin:/usr/bin`,
		)
		if err != nil {
			t.Fatalf("renderSystemdUnit: %v", err)
		}
		wantExec := `ExecStart="/home/alice/rk$test/my bin/repokeep" daemon --config "/home/alice/100%% \"$${RK_UNSET}\"/config.toml"`
		if !strings.Contains(unit, wantExec) {
			t.Fatalf("expected %q in unit:\n%s", wantExec, unit)
		}
		wantEnv := `Environment="PATH=/opt/$HOME/bin:/usr/bin"`
		if !strings.Contains(unit, wantEnv) {
			t.Fatalf("expected un-doubled dollar in Environment %q in unit:\n%s", wantEnv, unit)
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
		info := parseSystemdShow("LoadState=loaded\nActiveState=active\nMainPID=4242\n")
		if !systemdJobMatchesTarget(info, 4242, altCfg, defCfg, false) {
			t.Fatal("expected exact PID match to return true")
		}
	})

	t.Run("parses busctl structured ExecStart preserving spaces in config path", func(t *testing.T) {
		objPath, err := parseBusctlObjectPath([]byte(`{"type":"o","data":["/org/freedesktop/systemd1/unit/repokeep_2eservice"]}`))
		if err != nil || objPath != "/org/freedesktop/systemd1/unit/repokeep_2eservice" {
			t.Fatalf("parseBusctlObjectPath: got (%q, %v)", objPath, err)
		}

		rawExec := []byte(`{"type":"a(sasbttttuii)","data":[["/usr/local/bin/repokeep",["/usr/local/bin/repokeep","daemon","--config","/tmp/work notes.toml"],false,0,0,0,0,0,0,0]]}`)
		args, err := parseBusctlExecStartArgv(rawExec)
		if err != nil {
			t.Fatalf("expected parseBusctlExecStartArgv to succeed: %v", err)
		}
		info := parseSystemdShow("MainPID=9999\nActiveState=active\nLoadState=loaded\n")
		info.hasArgs = true
		info.args = args

		if !systemdJobMatchesTarget(info, 4242, "/tmp/work notes.toml", defCfg, false) {
			t.Fatal("expected matching spaced --config to return true")
		}
		if systemdJobMatchesTarget(info, 4242, "/tmp/work", defCfg, true) {
			t.Fatal("expected /tmp/work notes.toml unit NOT to match /tmp/work")
		}
		if systemdJobMatchesTarget(info, 4242, defCfg, defCfg, true) {
			t.Fatal("expected custom unit NOT to match default config")
		}
	})

	t.Run("does not infer default config from absent Environment override alone", func(t *testing.T) {
		info := parseSystemdShow("MainPID=0\nActiveState=active\nLoadState=loaded\n")
		info.hasArgs = true
		info.args = []string{"/usr/local/bin/repokeep", "daemon"}
		info.hasEnv = true
		info.env = []string{"PATH=/usr/bin"}
		if systemdJobMatchesTarget(info, 4242, defCfg, defCfg, false) {
			t.Fatal("expected absent REPOKEEP_CONFIG in unit Environment NOT to infer default config without preConfirmed")
		}
		if !systemdJobMatchesTarget(info, 4242, defCfg, defCfg, true) {
			t.Fatal("expected preConfirmed=true to authorize stop when no conflicting config is present")
		}

		// Explicitly empty REPOKEEP_CONFIG= affirmatively clears inherited manager env.
		info.env = []string{"PATH=/usr/bin", "REPOKEEP_CONFIG="}
		if !systemdJobMatchesTarget(info, 4242, defCfg, defCfg, false) {
			t.Fatal("expected explicit empty REPOKEEP_CONFIG= to match default config")
		}
		if systemdJobMatchesTarget(info, 4242, altCfg, defCfg, true) {
			t.Fatal("expected explicit empty REPOKEEP_CONFIG= NOT to match custom config")
		}
	})

	t.Run("matches structured REPOKEEP_CONFIG with spaces in Environment", func(t *testing.T) {
		rawEnv := []byte(`{"type":"as","data":["PATH=/usr/bin","REPOKEEP_CONFIG=/tmp/work notes.toml"]}`)
		env, err := parseBusctlStringArray(rawEnv)
		if err != nil {
			t.Fatalf("expected parseBusctlStringArray to succeed: %v", err)
		}
		info := parseSystemdShow("MainPID=8888\nActiveState=active\nLoadState=loaded\n")
		info.hasArgs = true
		info.args = []string{"/usr/local/bin/repokeep", "daemon"}
		info.hasEnv = true
		info.env = env
		if !systemdJobMatchesTarget(info, 4242, "/tmp/work notes.toml", defCfg, false) {
			t.Fatal("expected structured REPOKEEP_CONFIG match to return true")
		}
		if systemdJobMatchesTarget(info, 4242, "/tmp/work", defCfg, true) {
			t.Fatal("expected structured REPOKEEP_CONFIG with spaces NOT to match prefix /tmp/work")
		}
		if systemdJobMatchesTarget(info, 4242, defCfg, defCfg, true) {
			t.Fatal("expected REPOKEEP_CONFIG unit NOT to match default config")
		}
	})

	t.Run("falls back to preConfirmed when structured argv unavailable", func(t *testing.T) {
		info := parseSystemdShow("MainPID=7777\nActiveState=active\nExecStart={ path=/usr/local/bin/repokeep ; argv[]=/usr/local/bin/repokeep daemon --config /tmp/work notes.toml ; ignore_errors=no }\n")
		if info.hasArgs {
			t.Fatal("expected parseSystemdShow not to parse ambiguous space-joined ExecStart")
		}
		if !systemdJobMatchesTarget(info, 4242, "/tmp/work", defCfg, true) {
			t.Fatal("expected preConfirmed=true fallback")
		}
		if systemdJobMatchesTarget(info, 4242, "/tmp/work", defCfg, false) {
			t.Fatal("expected preConfirmed=false when PID mismatches and structured argv unavailable")
		}
	})
}
