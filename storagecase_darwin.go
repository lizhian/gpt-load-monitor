package main

import (
	"cmp"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// APFS treats canonically equivalent names as aliases, including on
// case-sensitive volumes. No file is created to probe a missing name.
func sameStorageName(dir, a, b string) bool {
	a, b = fileNFD(a), fileNFD(b)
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
	// Some letters (notably Cherokee) remain simple case pairs after
	// expansion. Compare those using Unicode simple folding as well.
	return strings.EqualFold(fileNFD(fold.String(a)), fileNFD(fold.String(b)))
}

// x/text limits long runs of combining marks by inserting a grapheme
// joiner. APFS only sees joiners actually present in the name. In that
// rare case decompose each original rune and sort each run of marks by
// canonical combining class, preserving the order of equal classes.
func fileNFD(name string) string {
	if normalized := norm.NFD.String(name); !strings.Contains(normalized, norm.GraphemeJoiner) {
		return normalized
	}
	var chars []rune
	for _, r := range name {
		chars = append(chars, []rune(norm.NFD.String(string(r)))...)
	}
	class := func(r rune) uint8 { return norm.NFD.PropertiesString(string(r)).CCC() }
	for i := 0; i < len(chars); {
		if class(chars[i]) == 0 {
			i++
			continue
		}
		start := i
		for i < len(chars) && class(chars[i]) != 0 {
			i++
		}
		slices.SortStableFunc(chars[start:i], func(a, b rune) int { return cmp.Compare(class(a), class(b)) })
	}
	return string(chars)
}
