package period

import (
	"testing"
	"time"
)

func TestMidnightUsesBeijingAcrossYearBoundary(t *testing.T) {
	want := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{want, want.Add(time.Hour), want.Add(24*time.Hour - time.Nanosecond)} {
		if got := Midnight(at); !got.Equal(want) || got.Day() != 1 || got.Hour() != 0 {
			t.Errorf("midnight at %v: %v", at, got)
		}
	}
}
