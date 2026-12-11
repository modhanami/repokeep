//go:build !darwin && !windows && !linux

package service

import "errors"

var errUnsupportedOS = errors.New("repokeep login service supports macOS, Windows, and Linux only")

func Install(binaryPath, configPath string) error { return errUnsupportedOS }
func OwnsPID(targetPID int) (bool, error) { return false, nil }
func StopLoaded(targetPID int, configPath, defaultConfigPath string, preConfirmed bool) error {
	return nil
}
func Uninstall() error                                      { return errUnsupportedOS }
func IsInstalled() bool                                     { return false }
func Status() (string, error)                               { return "unsupported OS", errUnsupportedOS }
func StartDetached(binaryPath string, args ...string) error { return errUnsupportedOS }
