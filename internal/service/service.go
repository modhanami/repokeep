package service

// Package service manages OS login auto-start registration on macOS, Windows, and Linux.
// Platform implementations live in service_darwin.go, service_windows.go, service_linux.go, and service_other.go.

const (
	// ServiceLabel is the macOS LaunchAgent label.
	ServiceLabel = "com.modhanami.repokeep"
	// WindowsRunName is the HKCU Run value name on Windows.
	WindowsRunName = "repokeep"
	// SystemdUnitName is the Linux systemd user service unit name.
	SystemdUnitName = "repokeep.service"
)
