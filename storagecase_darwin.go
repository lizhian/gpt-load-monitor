package main

import "syscall"

// APFS volumes on the same machine can have different case rules.
// If the volume cannot answer, reject ambiguous names without writing a probe.
func caseSensitiveDirectory(path string) bool {
	const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's sys/unistd.h
	sensitive, err := syscall.Pathconf(path, pcCaseSensitive)
	return err == nil && sensitive == 1
}
