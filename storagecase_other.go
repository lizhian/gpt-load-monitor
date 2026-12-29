//go:build !darwin

package main

import (
	"runtime"
	"strings"
)

// Only for names that do not exist yet. Existing paths use os.SameFile.
func sameStorageName(_ string, a, b string) bool {
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}
