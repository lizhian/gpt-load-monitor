//go:build !darwin

package main

import "runtime"

// Only used for names that do not exist yet. Existing paths are always
// checked with os.SameFile.
func caseSensitiveDirectory(string) bool {
	return runtime.GOOS != "windows"
}
