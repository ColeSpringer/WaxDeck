package syncsource

import (
	"testing"
	"time"
)

// A date says how closely it is known without moving by as much as a
// millisecond, and one of YouTube's own, whole seconds, is exact.
func TestADateSaysHowCloselyItIsKnown(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 3, 14, 20, 5, 678_999_321, time.UTC)
	for p, word := range map[DatePrecision]string{
		DateToDay: "day", DateToWeek: "week", DateToMonth: "month", DateToYear: "year",
	} {
		marked := Approximate(at, p)
		if off := at.Sub(marked); off < 0 || off >= time.Millisecond {
			t.Errorf("%q moves the date by %v", word, off)
		}
		if got := PrecisionOf(time.Unix(0, marked.UnixNano())); got != p || got.String() != word {
			t.Errorf("read back it is %v (%q), want %v (%q)", got, got, p, word)
		}
	}
	for name, own := range map[string]time.Time{"YouTube's": at.Truncate(time.Second), "none": {}} {
		if p := PrecisionOf(own); p != DateExact || p.String() != "" {
			t.Errorf("%s reads as known to within %q, want exactly", name, p)
		}
	}
	// One given by the videos around it, in a show followed for longer than
	// dates have said how closely they are known.
	for _, over := range []time.Duration{999 * time.Millisecond, 500 * time.Microsecond, 7 * time.Microsecond, 1} {
		if p := PrecisionOf(at.Truncate(time.Second).Add(over)); p != DateToDay {
			t.Errorf("%v past the second reads as known to within %q, want a day", over, p)
		}
	}
}
