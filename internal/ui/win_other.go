//go:build !windows

package ui

func initWindow()             {}
func showWindow(bool)         {}
func animationsEnabled() bool { return true }
func readClipboard() string   { return "" }
