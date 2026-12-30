package host

import "golang.org/x/sys/windows"

var setExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

// keepAwake holds off display sleep until the returned call. Both must run on one locked thread.
func keepAwake() (restore func()) {
	const continuous, system, display = 0x80000000, 1, 2
	setExecutionState.Call(continuous | system | display)
	return func() { setExecutionState.Call(continuous) }
}
