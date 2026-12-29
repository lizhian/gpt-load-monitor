package main

import (
	"syscall"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// APFS treats canonically equivalent names as aliases, including on
// case-sensitive volumes. No file is created to probe a missing name.
func sameStorageName(dir, a, b string) bool {
	a, b = norm.NFD.String(a), norm.NFD.String(b)
	if a == b {
		return true
	}
	const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's sys/unistd.h
	if sensitive, err := syscall.Pathconf(dir, pcCaseSensitive); err == nil && sensitive == 1 {
		return false
	}
	// A single letter can fold to several characters (e.g. ß → ss).
	// Full case folding can also change canonical ordering.
	fold := cases.Fold()
	return norm.NFD.String(fold.String(a)) == norm.NFD.String(fold.String(b))
}
