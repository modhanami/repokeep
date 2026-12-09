//go:build !darwin && !windows

package service

import "errors"

var errUnsupportedOS = errors.New("repokeep login service supports macOS and Windows only")

func Install(binaryPath, configPath string) error           { return errUnsupportedOS }
func StopLoaded(targetPID int, configPath string) error       { return nil }
func Uninstall() error                                      { return errUnsupportedOS }
func IsInstalled() bool                                     { return false }
func Status() (string, error)                               { return "unsupported OS", errUnsupportedOS }
func StartDetached(binaryPath string, args ...string) error { return errUnsupportedOS }
