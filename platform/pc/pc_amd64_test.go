package pc

import (
	"testing"
	"time"
)

func TestDays(t *testing.T) {
	for d := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() < 2110; d = d.AddDate(0, 0, 1) {
		if got := days(uint64(d.Year()), uint64(d.Month()), uint64(d.Day())); got != uint64(d.Unix()/86400) {
			t.Fatalf("%v: %d", d, got)
		}
	}
}
