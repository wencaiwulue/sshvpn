package util

import "runtime"

// IsWindows reports whether the current platform is Windows.
func IsWindows() bool { return runtime.GOOS == "windows" }
