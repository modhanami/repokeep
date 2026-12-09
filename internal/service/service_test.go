package service

import "testing"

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
