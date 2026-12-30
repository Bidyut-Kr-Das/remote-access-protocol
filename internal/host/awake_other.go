//go:build !windows

package host

func keepAwake() (restore func()) { return func() {} }
