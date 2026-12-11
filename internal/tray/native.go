package tray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"fyne.io/systray"
	"github.com/gen2brain/beeep"

	"github.com/modhanami/repokeep/internal/syncer"
)

const maxTrayRepoSlots = 10

// RepoMenuSpec describes a repository shown in the tray menu.
type RepoMenuSpec struct {
	Name   string
	Path   string
	Paused bool
}

// NativeCallbacks wires tray menu actions back into the daemon.
type NativeCallbacks struct {
	OnSyncRepo         func(repoPath string)
	OnTogglePauseRepo  func(repoPath string)
	OnSyncAll          func()
	OnTogglePauseAll   func() bool
	OnToggleAutoStart  func(enable bool) error
	IsAutoStartEnabled func() bool
	ConfigPath         string
	LogPath            string
	OnQuit             func()
}

type repoSlot struct {
	parent    *systray.MenuItem
	status    *systray.MenuItem
	syncBtn   *systray.MenuItem
	pauseBtn  *systray.MenuItem
	openBtn   *systray.MenuItem
	repoPath  string
	repoName  string
	paused    bool
}

// NativeUI runs a macOS/Windows/Linux system tray icon and native OS notifications.
type NativeUI struct {
	mu           sync.Mutex
	autoStartMu  sync.Mutex
	ready        bool
	closed       bool
	repos        []RepoMenuSpec
	snapshots    map[string]StatusSnapshot
	slots        []*repoSlot
	emptyItem    *systray.MenuItem
	overflowItem *systray.MenuItem
	pauseAllItem *systray.MenuItem
	quitOnce     sync.Once
}

// NewNativeUI constructs a NativeUI instance.
func NewNativeUI() *NativeUI {
	return &NativeUI{
		snapshots: make(map[string]StatusSnapshot),
	}
}

// SyncRepos updates the displayed repositories dynamically when config reloads.
func (n *NativeUI) SyncRepos(repos []RepoMenuSpec) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.repos = append([]RepoMenuSpec(nil), repos...)
	if n.ready && !n.closed {
		n.refreshReposLocked()
		n.refreshLocked()
	}
}

// Run blocks on the main OS thread running the native tray loop until quit or ctx cancel.
func (n *NativeUI) Run(ctx context.Context, initialRepos []RepoMenuSpec, cb NativeCallbacks) {
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	n.mu.Lock()
	n.repos = append([]RepoMenuSpec(nil), initialRepos...)
	n.mu.Unlock()

	openWithFallback := func(label, target string) {
		reportWaitErr := func(err error) {
			_ = n.Notify("repokeep open error", fmt.Sprintf("could not open %s: %v", label, err))
		}
		_, err := os.Stat(target)
		if err == nil {
			if openErr := openTextFile(target, reportWaitErr); openErr != nil {
				reportWaitErr(openErr)
			}
			return
		}
		if !errors.Is(err, os.ErrNotExist) {
			_ = n.Notify("repokeep open error", fmt.Sprintf("could not inspect %s: %v", label, err))
			return
		}
		if openErr := openPath(filepath.Dir(target), func(err error) {
			_ = n.Notify("repokeep open error", fmt.Sprintf("could not open %s directory: %v", label, err))
		}); openErr != nil {
			_ = n.Notify("repokeep open error", fmt.Sprintf("could not open %s directory: %v", label, openErr))
		}
	}

	onReady := func() {
		systray.SetIcon(IconBytes(ColorGreen))
		systray.SetTooltip("repokeep")

		header := systray.AddMenuItem("repokeep", "Automatic Git + Git LFS sync")
		header.Disable()

		n.mu.Lock()
		n.emptyItem = systray.AddMenuItem("No repos registered (repokeep add .)", "Register a repository via CLI")
		n.emptyItem.Disable()

		n.slots = make([]*repoSlot, maxTrayRepoSlots)
		for i := 0; i < maxTrayRepoSlots; i++ {
			parent := systray.AddMenuItem("", "")
			statusItem := parent.AddSubMenuItem("Status: idle", "Latest sync status")
			statusItem.Disable()
			syncBtn := parent.AddSubMenuItem("Sync Now", "Run sync immediately for this repo")
			pauseBtn := parent.AddSubMenuItem("Pause", "Pause or resume syncing for this repo")
			openBtn := parent.AddSubMenuItem("Open Folder", "Open repository folder")
			parent.Hide()

			slot := &repoSlot{
				parent:   parent,
				status:   statusItem,
				syncBtn:  syncBtn,
				pauseBtn: pauseBtn,
				openBtn:  openBtn,
			}
			n.slots[i] = slot

			go func(sl *repoSlot) {
				for {
					select {
					case <-runCtx.Done():
						return
					case <-sl.syncBtn.ClickedCh:
						n.mu.Lock()
						p := sl.repoPath
						n.mu.Unlock()
						if p != "" && cb.OnSyncRepo != nil {
							go cb.OnSyncRepo(p)
						}
					case <-sl.pauseBtn.ClickedCh:
						n.mu.Lock()
						p := sl.repoPath
						n.mu.Unlock()
						if p != "" && cb.OnTogglePauseRepo != nil {
							go cb.OnTogglePauseRepo(p)
						}
					case <-sl.openBtn.ClickedCh:
						n.mu.Lock()
						p := sl.repoPath
						n.mu.Unlock()
						if p != "" {
							go func(dir string) {
								reportErr := func(err error) {
									_ = n.Notify("repokeep open error", fmt.Sprintf("could not open folder %s: %v", dir, err))
								}
								if err := openPath(dir, reportErr); err != nil {
									reportErr(err)
								}
							}(p)
						}
					}
				}
			}(slot)
		}

		n.overflowItem = systray.AddMenuItem("", "Run repokeep status to see all repositories")
		n.overflowItem.Disable()
		n.overflowItem.Hide()

		systray.AddSeparator()
		syncAllItem := systray.AddMenuItem("Sync All", "Run sync on all watched repos")
		pauseAllItem := systray.AddMenuItem("Pause All", "Pause or resume background syncing")
		n.pauseAllItem = pauseAllItem

		systray.AddSeparator()
		autoStartChecked := cb.IsAutoStartEnabled != nil && cb.IsAutoStartEnabled()
		autoStartItem := systray.AddMenuItemCheckbox("Start at Login", "Automatically launch repokeep when you sign in", autoStartChecked)
		openConfigItem := systray.AddMenuItem("Open Config", "Open config.toml")
		openLogsItem := systray.AddMenuItem("Open Logs", "Open repokeep log file")

		systray.AddSeparator()
		quitItem := systray.AddMenuItem("Quit", "Stop repokeep")

		n.ready = true
		n.refreshReposLocked()
		n.refreshLocked()
		n.mu.Unlock()

		go func() {
			for {
				select {
				case <-runCtx.Done():
					n.Quit()
					return
				case <-syncAllItem.ClickedCh:
					if cb.OnSyncAll != nil {
						go cb.OnSyncAll()
					}
				case <-pauseAllItem.ClickedCh:
					if cb.OnTogglePauseAll != nil {
						go func() {
							paused := cb.OnTogglePauseAll()
							n.mu.Lock()
							if n.pauseAllItem != nil && !n.closed {
								if paused {
									n.pauseAllItem.SetTitle("Resume All")
								} else {
									n.pauseAllItem.SetTitle("Pause All")
								}
							}
							n.mu.Unlock()
						}()
					}
				case <-autoStartItem.ClickedCh:
					if cb.OnToggleAutoStart != nil {
						go func() {
							n.autoStartMu.Lock()
							defer n.autoStartMu.Unlock()
							want := !autoStartItem.Checked()
							if err := cb.OnToggleAutoStart(want); err != nil {
								_ = n.Notify("repokeep auto-start error", err.Error())
								return
							}
							n.mu.Lock()
							closed := n.closed
							n.mu.Unlock()
							if closed {
								return
							}
							if want {
								autoStartItem.Check()
							} else {
								autoStartItem.Uncheck()
							}
						}()
					}
				case <-openConfigItem.ClickedCh:
					if cb.ConfigPath != "" {
						go openWithFallback("config", cb.ConfigPath)
					}
				case <-openLogsItem.ClickedCh:
					if cb.LogPath != "" {
						go openWithFallback("logs", cb.LogPath)
					}
				case <-quitItem.ClickedCh:
					n.Quit()
					return
				}
			}
		}()
	}

	onExit := func() {
		n.mu.Lock()
		n.closed = true
		n.mu.Unlock()
		runCancel()
		if cb.OnQuit != nil {
			cb.OnQuit()
		}
	}

	systray.Run(onReady, onExit)
}

// Quit stops the tray loop safely.
func (n *NativeUI) Quit() {
	n.quitOnce.Do(func() {
		systray.Quit()
	})
}

// Update stores a repo's latest status and refreshes the tray icon and menu.
func (n *NativeUI) Update(snap StatusSnapshot) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.snapshots[snap.RepoPath] = snap
	if n.ready && !n.closed {
		n.refreshLocked()
	}
}

// Notify shows a native OS desktop notification.
func (n *NativeUI) Notify(title, body string) error {
	if err := beeep.Notify(title, body, ""); err != nil {
		fmt.Fprintf(os.Stderr, "[ALERT] %s: %s (toast error: %v)\n", title, body, err)
		return err
	}
	return nil
}

func (n *NativeUI) refreshReposLocked() {
	if len(n.repos) == 0 {
		if n.emptyItem != nil {
			n.emptyItem.Show()
		}
		for _, sl := range n.slots {
			sl.repoPath = ""
			sl.repoName = ""
			sl.paused = false
			sl.parent.Hide()
		}
		if n.overflowItem != nil {
			n.overflowItem.Hide()
		}
		systray.SetTooltip("repokeep (0 repos)")
		return
	}

	if n.emptyItem != nil {
		n.emptyItem.Hide()
	}

	allPaused := true
	visible := len(n.repos)
	if visible > len(n.slots) {
		visible = len(n.slots)
	}
	for i := 0; i < len(n.slots); i++ {
		sl := n.slots[i]
		if i < visible {
			r := n.repos[i]
			if !r.Paused {
				allPaused = false
			}
			sl.repoPath = r.Path
			sl.repoName = r.Name
			if sl.repoName == "" {
				sl.repoName = filepath.Base(r.Path)
			}
			sl.paused = r.Paused
			sl.parent.SetTooltip(r.Path)
			if r.Paused {
				sl.pauseBtn.SetTitle("Resume")
			} else {
				sl.pauseBtn.SetTitle("Pause")
			}
			sl.parent.Show()
		} else {
			sl.repoPath = ""
			sl.repoName = ""
			sl.paused = false
			sl.parent.Hide()
		}
	}
	for i := visible; i < len(n.repos); i++ {
		if !n.repos[i].Paused {
			allPaused = false
		}
	}

	if n.overflowItem != nil {
		if len(n.repos) > len(n.slots) {
			n.overflowItem.SetTitle(fmt.Sprintf("+%d more (run repokeep status)", len(n.repos)-len(n.slots)))
			n.overflowItem.Show()
		} else {
			n.overflowItem.Hide()
		}
	}

	if n.pauseAllItem != nil {
		if allPaused {
			n.pauseAllItem.SetTitle("Resume All")
		} else {
			n.pauseAllItem.SetTitle("Pause All")
		}
	}
}

func (n *NativeUI) aggregateStatusLocked() (Color, string) {
	if len(n.repos) == 0 {
		return ColorGrey, "repokeep (0 repos)"
	}
	agg := ColorGreen
	tooltip := "repokeep: synced"
	for _, r := range n.repos {
		snap, ok := n.snapshots[r.Path]
		if !ok {
			if r.Paused && colorPriority(ColorGrey) > colorPriority(agg) {
				agg = ColorGrey
				tooltip = "repokeep: paused"
			}
			continue
		}
		if colorPriority(snap.Color) > colorPriority(agg) {
			agg = snap.Color
			tooltip = fmt.Sprintf("repokeep: %s", snap.Message)
		}
	}
	return agg, tooltip
}

func (n *NativeUI) refreshLocked() {
	if len(n.repos) == 0 {
		systray.SetIcon(IconBytes(ColorGrey))
		systray.SetTooltip("repokeep (0 repos)")
		return
	}

	for _, sl := range n.slots {
		if sl.repoPath == "" {
			continue
		}
		snap, ok := n.snapshots[sl.repoPath]
		if !ok {
			if sl.paused {
				sl.parent.SetTitle(fmt.Sprintf("%s: paused", sl.repoName))
				sl.status.SetTitle("Status: paused")
			} else {
				sl.parent.SetTitle(fmt.Sprintf("%s: starting", sl.repoName))
				sl.status.SetTitle("Status: starting")
			}
			continue
		}

		sl.parent.SetTitle(fmt.Sprintf("%s: %s", sl.repoName, snap.Message))
		ts := ""
		if !snap.UpdatedAt.IsZero() {
			ts = " (" + snap.UpdatedAt.Format("15:04:05") + ")"
		}
		sl.status.SetTitle(fmt.Sprintf("Status: %s%s", snap.State, ts))
	}

	agg, tooltip := n.aggregateStatusLocked()
	systray.SetIcon(IconBytes(agg))
	systray.SetTooltip(tooltip)
}

func colorPriority(c Color) int {
	switch c {
	case ColorRed:
		return 4
	case ColorAmber:
		return 3
	case ColorGrey:
		return 2
	case ColorGreen:
		return 1
	default:
		return 0
	}
}

// Ensure NativeUI satisfies UI and Notifier at compile time.
var (
	_ UI       = (*NativeUI)(nil)
	_ Notifier = (*NativeUI)(nil)
	_          = syncer.StateSynced
)
