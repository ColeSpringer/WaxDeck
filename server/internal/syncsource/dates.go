package syncsource

import "time"

// DatePrecision is how closely a YouTube video's date is known: as YouTube
// gives it, or to within a unit of the age its list states ("8 months ago").
type DatePrecision int

const (
	DateExact DatePrecision = iota
	DateToDay
	DateToWeek
	DateToMonth
	DateToYear
)

// String is the API's word for it, "" for an exact date.
func (p DatePrecision) String() string {
	switch p {
	case DateToDay:
		return "day"
	case DateToWeek:
		return "week"
	case DateToMonth:
		return "month"
	case DateToYear:
		return "year"
	}
	return ""
}

// Approximate marks at as known to within p. The catalog keeps a date as one
// number and YouTube's own are whole seconds, so the mark rides below the
// millisecond.
func Approximate(at time.Time, p DatePrecision) time.Time {
	return at.Truncate(time.Millisecond).Add(time.Duration(p) * time.Microsecond)
}

// PrecisionOf is how closely a YouTube video's stored date is known. Any other
// fraction of a second is of a date given here too, one that says no unit.
func PrecisionOf(at time.Time) DatePrecision {
	p := DatePrecision(at.Nanosecond() / 1000 % 1000)
	switch {
	case at.Nanosecond() == 0:
		return DateExact
	case p < DateToDay || p > DateToYear:
		return DateToDay
	}
	return p
}
