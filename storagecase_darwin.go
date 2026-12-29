package main

import (
	"strings"
	"syscall"

	"golang.org/x/text/unicode/norm"
)

// APFS treats canonically equivalent names as aliases, including on
// case-sensitive volumes. No file is created to probe a missing name.
func sameStorageName(dir, a, b string) bool {
	a, b = norm.NFC.String(a), norm.NFC.String(b)
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's sys/unistd.h
	sensitive, err := syscall.Pathconf(dir, pcCaseSensitive)
	return err != nil || sensitive != 1
}
