package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/service"
	"github.com/modhanami/repokeep/internal/syncer"
	"github.com/modhanami/repokeep/internal/tray"
	"github.com/modhanami/repokeep/internal/watcher"
)

const alertCooldown = 30 * time.Minute

// Options configures a Daemon instance.
type Options struct {
	ConfigPath     string
	Version        string
	Logger         *logging.Logger
	UI             tray.UI
	Notifier       tray.Notifier
	OnReposChanged func([]config.RepoConfig)
	OnShutdown     func()
}

type repoWorker struct {
	repo        config.RepoConfig
	effCfg      config.Config
	cancel      context.CancelFunc
	triggerCh   chan struct{}
	done        chan struct{}
	alertMu     sync.Mutex
	lastAlert   string
	lastAlertAt time.Time
}

// Daemon coordinates per-repo watchers, periodic syncs, live config reload,
// alert deduplication, and the local IPC control plane.
type Daemon struct {
	cfgPath        string
	version        string
	startedAt      time.Time
	logger         *logging.Logger
	ui             tray.UI
	notifier       tray.Notifier
	onReposChanged func([]config.RepoConfig)
	onShutdown     func()

	runner *gitexec.Runner
	syncer *syncer.Syncer

	cfgMu       sync.Mutex
	reconcileMu sync.Mutex

	mu        sync.Mutex
	parentCtx context.Context
	runCancel context.CancelFunc
	stopping  bool
	cfgGen    uint64
	cfg       config.Config
	workers   map[string]*repoWorker
	statuses  map[string]ipc.RepoStatus
	ipcServer *ipc.Server
}

// New creates a Daemon and loads the initial config.
func New(opts Options) (*Daemon, error) {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	runner := gitexec.NewRunner()
	return &Daemon{
		cfgPath:        opts.ConfigPath,
		version:        opts.Version,
		startedAt:      time.Now(),
		logger:         opts.Logger,
		ui:             opts.UI,
		notifier:       opts.Notifier,
		onReposChanged: opts.OnReposChanged,
		onShutdown:     opts.OnShutdown,
		runner:         runner,
		syncer:         syncer.New(runner),
		cfg:            cfg,
		workers:        make(map[string]*repoWorker),
		statuses:       make(map[string]ipc.RepoStatus),
	}, nil
}

// Start binds the local IPC server (enforcing single-instance) and launches repo workers.
func (d *Daemon) Start(ctx context.Context) error {
	srv, err := ipc.NewServer(d.cfgPath, d)
	if err != nil {
		return err
	}

	runCtx, runCancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.stopping = false
	d.parentCtx = runCtx
	d.runCancel = runCancel
	d.ipcServer = srv
	d.mu.Unlock()

	go func() {
		if err := srv.Serve(); err != nil {
			d.logError("", "ipc server error: %v", err)
		}
	}()

	d.reconcileWorkers()
	d.logInfo("", "daemon started (pid=%d, repos=%d, config=%s)", os.Getpid(), len(d.Repos()), d.cfgPath)
	return nil
}

// Stop shuts down the IPC server and waits for all repo workers to exit.
func (d *Daemon) Stop() {
	d.mu.Lock()
	d.stopping = true
	runCancel := d.runCancel
	d.runCancel = nil
	srv := d.ipcServer
	d.ipcServer = nil
	d.mu.Unlock()

	if runCancel != nil {
		runCancel()
	}

	var closeErr error
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		closeErr = srv.Close(shutCtx)
		cancel()
		if closeErr != nil {
			d.logError("", "ipc server close failed: %v", closeErr)
		}
	}

	// Serialize with any in-flight reconcileWorkers so no new workers can be created during Stop.
	d.reconcileMu.Lock()
	d.mu.Lock()
	workers := make([]*repoWorker, 0, len(d.workers))
	for k, w := range d.workers {
		workers = append(workers, w)
		delete(d.workers, k)
	}
	d.mu.Unlock()

	for _, w := range workers {
		w.cancel()
	}
	for _, w := range workers {
		<-w.done
	}
	d.reconcileMu.Unlock()

	if closeErr != nil {
		d.logWarn("", "daemon stopped with ipc close error: %v", closeErr)
	} else {
		d.logInfo("", "daemon stopped")
	}
}

// Repos returns a copy of the currently loaded repo list.
func (d *Daemon) Repos() []config.RepoConfig {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]config.RepoConfig, len(d.cfg.Repos))
	copy(out, d.cfg.Repos)
	return out
}

// TriggerSyncAll triggers an async sync across all active repo workers.
func (d *Daemon) TriggerSyncAll() {
	d.mu.Lock()
	workers := make([]*repoWorker, 0, len(d.workers))
	for _, w := range d.workers {
		workers = append(workers, w)
	}
	d.mu.Unlock()
	for _, w := range workers {
		select {
		case w.triggerCh <- struct{}{}:
		default:
		}
	}
}

// TriggerSyncRepo triggers an async sync for a single repo by path.
func (d *Daemon) TriggerSyncRepo(repoPath string) {
	d.mu.Lock()
	w := d.workers[workerKey(repoPath)]
	d.mu.Unlock()
	if w != nil {
		select {
		case w.triggerCh <- struct{}{}:
		default:
		}
	}
}

// AllPaused reports whether every configured repo is currently paused.
func (d *Daemon) AllPaused() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.cfg.Repos) == 0 {
		return false
	}
	for _, r := range d.cfg.Repos {
		if !r.Paused {
			return false
		}
	}
	return true
}

// Ping implements ipc.Handler.
func (d *Daemon) Ping() ipc.PingResponse {
	return ipc.PingResponse{
		PID:                os.Getpid(),
		Version:            d.version,
		StartedAt:          d.startedAt,
		ConfigPath:         d.cfgPath,
		SupportsPathTarget: true,
	}
}

// Status implements ipc.Handler.
func (d *Daemon) Status(ctx context.Context) ipc.StatusResponse {
	d.mu.Lock()
	repos := append([]config.RepoConfig(nil), d.cfg.Repos...)
	snapCopy := make(map[string]ipc.RepoStatus, len(d.statuses))
	for k, v := range d.statuses {
		snapCopy[k] = v
	}
	d.mu.Unlock()

	logPath := ""
	if d.logger != nil {
		logPath = d.logger.Path()
	}

	out := ipc.StatusResponse{
		PID:              os.Getpid(),
		Version:          d.version,
		StartedAt:        d.startedAt,
		ConfigPath:       d.cfgPath,
		LogPath:          logPath,
		ServiceInstalled: service.IsInstalled(),
		PausedAll:        len(repos) > 0,
		Repos:            make([]ipc.RepoStatus, 0, len(repos)),
	}

	for _, r := range repos {
		if !r.Paused {
			out.PausedAll = false
		}
		key := workerKey(r.Path)
		st, ok := snapCopy[key]
		if !ok {
			st = ipc.RepoStatus{
				Name:    r.DisplayName(),
				Path:    r.Path,
				Branch:  r.Branch,
				Remote:  r.Remote,
				Paused:  r.Paused,
				State:   syncer.StateIdle,
				Color:   string(tray.ColorForState(syncer.StateIdle)),
				Message: "starting",
			}
		}
		st.Name = r.DisplayName()
		st.Branch = r.Branch
		st.Remote = r.Remote
		st.Paused = r.Paused

		// Enrich with fast local git metadata.
		if cur, err := d.runner.CurrentBranch(ctx, r.Path); err == nil {
			if cur == "" {
				st.CurrentBranch = "(detached)"
			} else {
				st.CurrentBranch = cur
			}
		} else {
			st.CurrentBranch = "ERR"
		}
		if entries, err := d.runner.StatusPaths(ctx, r.Path); err == nil {
			st.DirtyCount = len(entries)
		}
		if ahead, behind, err := d.runner.AheadBehind(ctx, r.Path, r.Remote, r.Branch); err == nil {
			st.Ahead = ahead
			st.Behind = behind
		}
		if conflicts, err := d.runner.ConflictBranches(ctx, r.Path); err == nil {
			st.ConflictBranches = conflicts
		}

		out.Repos = append(out.Repos, st)
	}
	return out
}

// Sync implements ipc.Handler: runs a serialized sync immediately for req (or all repos).
func (d *Daemon) Sync(ctx context.Context, req ipc.TargetRequest) (ipc.SyncResponse, error) {
	d.mu.Lock()
	cfg := d.cfg
	d.mu.Unlock()

	var selected []config.RepoConfig
	switch {
	case strings.TrimSpace(req.Path) != "":
		_, repo, err := cfg.FindRepoByPath(req.Path)
		if err != nil {
			return ipc.SyncResponse{}, err
		}
		selected = []config.RepoConfig{*repo}
	case strings.TrimSpace(req.Target) != "":
		_, repo, err := cfg.FindRepo(req.Target)
		if err != nil {
			return ipc.SyncResponse{}, err
		}
		selected = []config.RepoConfig{*repo}
	default:
		selected = cfg.Repos
	}

	res := ipc.SyncResponse{Results: make([]ipc.SyncItem, 0, len(selected))}
	for _, repo := range selected {
		rep, err := d.runSyncForRepo(ctx, nil, repo, cfg)
		item := ipc.SyncItem{
			RepoName: repo.DisplayName(),
			Report:   rep,
		}
		if err != nil {
			item.Error = err.Error()
		}
		res.Results = append(res.Results, item)
	}
	return res, nil
}

// Reload implements ipc.Handler: reloads config.toml and reconciles repo workers + tray.
func (d *Daemon) Reload() (ipc.ActionResponse, error) {
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()

	cfg, err := config.Load(d.cfgPath)
	if err != nil {
		return ipc.ActionResponse{}, err
	}
	d.mu.Lock()
	d.cfg = cfg
	d.cfgGen++
	d.mu.Unlock()

	d.reconcileWorkers()
	d.logInfo("", "reloaded config (%d repo(s))", len(cfg.Repos))
	return ipc.ActionResponse{
		OK:      true,
		Count:   len(cfg.Repos),
		Message: fmt.Sprintf("reloaded %d repo(s)", len(cfg.Repos)),
	}, nil
}

// SetPaused implements ipc.Handler: updates config.toml paused state and reconciles live workers.
func (d *Daemon) SetPaused(req ipc.TargetRequest, paused bool) (ipc.ActionResponse, error) {
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()

	var count int
	cfg, err := config.Update(d.cfgPath, func(c *config.Config) error {
		var (
			n   int
			err error
		)
		if strings.TrimSpace(req.Path) != "" {
			n, err = c.SetPausedByPath(req.Path, paused)
		} else {
			n, err = c.SetPaused(req.Target, paused)
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("no matching repository found")
		}
		count = n
		return nil
	})
	if err != nil {
		return ipc.ActionResponse{}, err
	}

	d.mu.Lock()
	d.cfg = cfg
	d.cfgGen++
	d.mu.Unlock()

	d.reconcileWorkers()
	action := "resumed"
	if paused {
		action = "paused"
	}
	d.logInfo("", "%s %d repo(s)", action, count)
	return ipc.ActionResponse{
		OK:      true,
		Count:   count,
		Message: fmt.Sprintf("%s %d repo(s)", action, count),
	}, nil
}

// Shutdown implements ipc.Handler.
func (d *Daemon) Shutdown() {
	if d.onShutdown != nil {
		d.onShutdown()
	}
}

// Logger implements ipc.Handler.
func (d *Daemon) Logger() *logging.Logger {
	return d.logger
}

func (d *Daemon) reconcileWorkers() {
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()

	d.mu.Lock()
	if d.stopping {
		d.mu.Unlock()
		return
	}
	parentCtx := d.parentCtx
	cfg := d.cfg
	gen := d.cfgGen
	desired := make(map[string]config.RepoConfig, len(cfg.Repos))
	for _, r := range cfg.Repos {
		desired[workerKey(r.Path)] = r
	}

	var toStop []*repoWorker
	for k, w := range d.workers {
		r, exists := desired[k]
		nextEff := d.effectiveForWorker(cfg, r)
		if !exists || workerNeedsRestart(w, r, nextEff) {
			toStop = append(toStop, w)
			delete(d.workers, k)
			if !exists {
				delete(d.statuses, k)
			}
		}
	}
	d.mu.Unlock()

	for _, w := range toStop {
		w.cancel()
	}
	for _, w := range toStop {
		<-w.done
	}

	d.mu.Lock()
	if d.stopping || d.cfgGen != gen {
		d.mu.Unlock()
		return
	}
	for _, r := range cfg.Repos {
		k := workerKey(r.Path)
		if _, exists := d.workers[k]; exists {
			continue
		}
		if parentCtx == nil {
			continue
		}
		eff := d.effectiveForWorker(cfg, r)
		wCtx, cancel := context.WithCancel(parentCtx)
		w := &repoWorker{
			repo:      r,
			effCfg:    eff,
			cancel:    cancel,
			triggerCh: make(chan struct{}, 1),
			done:      make(chan struct{}),
		}
		d.workers[k] = w
		go d.runRepoLoop(wCtx, w, cfg)
	}
	reposCopy := append([]config.RepoConfig(nil), cfg.Repos...)
	cb := d.onReposChanged
	d.mu.Unlock()

	if cb != nil {
		cb(reposCopy)
	}
}

func (d *Daemon) effectiveForWorker(cfg config.Config, r config.RepoConfig) config.Config {
	eff, _, _, err := cfg.ResolveEffective(r)
	if err != nil {
		d.logWarn(r.DisplayName(), "falling back to global config (%v)", err)
		return cfg.EffectiveFor(r)
	}
	return eff
}

func workerNeedsRestart(w *repoWorker, next config.RepoConfig, nextEff config.Config) bool {
	if w.repo.Branch != next.Branch ||
		w.repo.Remote != next.Remote ||
		w.repo.Paused != next.Paused ||
		w.repo.Name != next.Name ||
		w.repo.PreCommitHook != next.PreCommitHook ||
		w.repo.PostPullHook != next.PostPullHook {
		return true
	}
	if w.repo.AutoLFSEnabled() != next.AutoLFSEnabled() {
		return true
	}
	if w.effCfg.DebounceSec != nextEff.DebounceSec ||
		w.effCfg.MaxWaitSec != nextEff.MaxWaitSec ||
		w.effCfg.MinPushIntervalSec != nextEff.MinPushIntervalSec ||
		w.effCfg.PullIntervalSec != nextEff.PullIntervalSec ||
		w.effCfg.LFSThresholdMB != nextEff.LFSThresholdMB ||
		w.effCfg.MaxFileMB != nextEff.MaxFileMB ||
		w.effCfg.OversizedPolicy != nextEff.OversizedPolicy ||
		w.effCfg.SyncMode != nextEff.SyncMode ||
		w.effCfg.CommitMessageTemplate != nextEff.CommitMessageTemplate ||
		strings.Join(w.effCfg.IgnoreGlobs, "\x00") != strings.Join(nextEff.IgnoreGlobs, "\x00") ||
		strings.Join(w.effCfg.LFSExtensions, "\x00") != strings.Join(nextEff.LFSExtensions, "\x00") {
		return true
	}
	return false
}

func (d *Daemon) runRepoLoop(ctx context.Context, w *repoWorker, cfg config.Config) {
	// Close w.done only after child scheduler and watcher goroutines have exited.
	defer close(w.done)
	var childWG sync.WaitGroup
	defer childWG.Wait()

	var sched *watcher.Scheduler

	runSync := func(runCtx context.Context) {
		_, _ = d.runSyncForRepo(runCtx, w, w.repo, cfg)
		if sched != nil {
			sched.RecordSyncEnd(time.Now())
		}
	}

	if w.repo.Paused {
		d.updateStatus(w, w.repo, syncer.SyncReport{
			RepoPath:    w.repo.Path,
			State:       syncer.StatePaused,
			Message:     "paused",
			CompletedAt: time.Now(),
		}, nil)
		<-ctx.Done()
		return
	}

	eff := w.effCfg
	if eff.SyncMode != config.SyncModePullOnly {
		sched = watcher.NewScheduler(
			time.Duration(eff.DebounceSec)*time.Second,
			time.Duration(eff.MaxWaitSec)*time.Second,
			time.Duration(eff.MinPushIntervalSec)*time.Second,
		)

		var ignoreErrMu sync.Mutex
		var lastIgnoreErrLog time.Time
		primary := watcher.FSNotifyBackend{
			IgnoreGlobs: eff.IgnoreGlobs,
			IgnoreCheck: func(relPaths []string) map[string]bool {
				res, err := d.runner.CheckIgnore(ctx, w.repo.Path, relPaths)
				if err != nil {
					if ctx.Err() == nil {
						ignoreErrMu.Lock()
						if time.Since(lastIgnoreErrLog) >= 30*time.Second {
							lastIgnoreErrLog = time.Now()
							d.logWarn(w.repo.DisplayName(), "git check-ignore failed: %v", err)
						}
						ignoreErrMu.Unlock()
					}
					return nil
				}
				return res
			},
			OnError: func(err error) {
				if ctx.Err() == nil {
					d.logWarn(w.repo.DisplayName(), "fsnotify watcher warning: %v", err)
				}
			},
		}
		fallback := watcher.PollBackend{
			Interval: 2 * time.Second,
			OnError: func(err error) {
				if ctx.Err() == nil {
					d.logWarn(w.repo.DisplayName(), "polling watcher scan error: %v", err)
				}
			},
		}

		childWG.Add(2)
		go func() {
			defer childWG.Done()
			sched.Run(ctx, runSync)
		}()
		go func() {
			defer childWG.Done()
			if err := primary.Watch(ctx, w.repo.Path, sched.NotifyChange); err != nil && ctx.Err() == nil {
				d.logWarn(w.repo.DisplayName(), "fsnotify watcher fallback to polling: %v", err)
				backoff := 5 * time.Second
				for ctx.Err() == nil {
					pollErr := fallback.Watch(ctx, w.repo.Path, sched.NotifyChange)
					if pollErr == nil || ctx.Err() != nil {
						return
					}
					d.logWarn(w.repo.DisplayName(), "polling watcher failed (retrying in %s): %v", backoff, pollErr)
					timer := time.NewTimer(backoff)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
					if backoff < time.Minute {
						backoff *= 2
						if backoff > time.Minute {
							backoff = time.Minute
						}
					}
				}
			}
		}()
	}

	// Initial sync on startup/reload, then periodic remote pull check.
	runSync(ctx)

	pullTicker := time.NewTicker(time.Duration(eff.PullIntervalSec) * time.Second)
	defer pullTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.triggerCh:
			runSync(ctx)
		case <-pullTicker.C:
			if sched != nil && !sched.CanRunPeriodic(time.Now()) {
				continue
			}
			runSync(ctx)
		}
	}
}

func (d *Daemon) runSyncForRepo(ctx context.Context, owner *repoWorker, repo config.RepoConfig, cfg config.Config) (syncer.SyncReport, error) {
	if !repo.Paused && d.ui != nil {
		d.ui.Update(tray.StatusSnapshot{
			RepoPath:  repo.Path,
			State:     syncer.StateSyncing,
			Color:     tray.ColorForState(syncer.StateSyncing),
			Message:   "syncing",
			UpdatedAt: time.Now(),
		})
	}

	rep, err := d.syncer.SyncOnce(ctx, repo, cfg)
	d.updateStatus(owner, repo, rep, err)

	name := repo.DisplayName()
	if err != nil {
		if rep.State == syncer.StateOffline {
			d.logWarn(name, "%s: %v", rep.Message, err)
		} else {
			d.logError(name, "%s: %v", rep.Message, err)
		}
	} else if rep.CommittedFiles > 0 || rep.Pulled || rep.Pushed || rep.ConflictBranch != "" || len(rep.SkippedOversized) > 0 {
		d.logInfo(name, "%s (committed=%d pulled=%t pushed=%t)", rep.Message, rep.CommittedFiles, rep.Pulled, rep.Pushed)
	}
	for _, w := range rep.Warnings {
		d.logWarn(name, "warning: %s", w)
	}

	d.maybeNotify(repo, rep, err)
	return rep, err
}

func (d *Daemon) updateStatus(owner *repoWorker, repo config.RepoConfig, rep syncer.SyncReport, err error) {
	now := rep.CompletedAt
	if now.IsZero() {
		now = time.Now()
	}
	color := tray.ColorForState(rep.State)

	d.mu.Lock()
	key := workerKey(repo.Path)
	if owner != nil && d.workers[key] != owner {
		d.mu.Unlock()
		return
	}
	st := d.statuses[key]
	st.Name = repo.DisplayName()
	st.Path = repo.Path
	st.Branch = repo.Branch
	st.Remote = repo.Remote
	st.Paused = repo.Paused
	st.State = rep.State
	st.Color = string(color)
	st.Message = rep.Message
	st.SkippedOversized = rep.SkippedOversized
	if err != nil {
		st.LastError = err.Error()
	} else {
		st.LastError = ""
	}
	if rep.State == syncer.StateSynced || rep.State == syncer.StateIdle {
		t := now
		st.LastSyncAt = &t
	}
	d.statuses[key] = st
	d.mu.Unlock()

	if d.ui != nil {
		d.ui.Update(tray.StatusSnapshot{
			RepoPath:       repo.Path,
			State:          rep.State,
			Color:          color,
			Message:        rep.Message,
			ConflictBranch: rep.ConflictBranch,
			UpdatedAt:      now,
		})
	}
}

func (d *Daemon) maybeNotify(repo config.RepoConfig, rep syncer.SyncReport, err error) {
	if d.notifier == nil {
		return
	}
	key := workerKey(repo.Path)

	// Determine whether this cycle warrants a desktop alert.
	shouldAlert := rep.State == syncer.StateNeedsAttention || len(rep.SkippedOversized) > 0
	if !shouldAlert {
		if rep.State == syncer.StateSynced || rep.State == syncer.StateIdle {
			d.mu.Lock()
			w := d.workers[key]
			d.mu.Unlock()
			if w != nil {
				w.alertMu.Lock()
				w.lastAlert = ""
				w.lastAlertAt = time.Time{}
				w.alertMu.Unlock()
			}
		}
		return
	}

	title := "repokeep needs attention"
	if rep.State != syncer.StateNeedsAttention && len(rep.SkippedOversized) > 0 {
		title = "repokeep warning"
	}
	body := rep.Message
	if err != nil && !strings.Contains(body, err.Error()) {
		body = fmt.Sprintf("%s (%v)", body, err)
	}
	alertKey := string(rep.State) + "|" + body

	d.mu.Lock()
	w := d.workers[key]
	d.mu.Unlock()

	if w == nil {
		if notifyErr := d.notifier.Notify(title, fmt.Sprintf("%s: %s", repo.DisplayName(), body)); notifyErr != nil {
			d.logWarn(repo.DisplayName(), "desktop notification failed: %v", notifyErr)
		}
		return
	}

	w.alertMu.Lock()
	defer w.alertMu.Unlock()

	now := time.Now()
	if w.lastAlert == alertKey && now.Sub(w.lastAlertAt) < alertCooldown {
		return
	}
	if notifyErr := d.notifier.Notify(title, fmt.Sprintf("%s: %s", repo.DisplayName(), body)); notifyErr != nil {
		d.logWarn(repo.DisplayName(), "desktop notification failed: %v", notifyErr)
		return
	}
	w.lastAlert = alertKey
	w.lastAlertAt = now
}

func (d *Daemon) logInfo(repo, format string, args ...any) {
	if d.logger != nil {
		d.logger.Info(repo, format, args...)
	}
}

func (d *Daemon) logWarn(repo, format string, args ...any) {
	if d.logger != nil {
		d.logger.Warn(repo, format, args...)
	}
}

func (d *Daemon) logError(repo, format string, args ...any) {
	if d.logger != nil {
		d.logger.Error(repo, format, args...)
	}
}

func workerKey(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}
