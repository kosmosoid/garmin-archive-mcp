package catalog

import "time"

// Date is a calendar date without time zone.
type Date struct {
	Y int
	M time.Month
	D int
}

const dateLayout = "2006-01-02"

func (d Date) t() time.Time { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, time.UTC) }

func fromTime(t time.Time) Date { return Date{t.Year(), t.Month(), t.Day()} }

// String formats the date as YYYY-MM-DD.
func (d Date) String() string { return d.t().Format(dateLayout) }

// ParseDate parses a YYYY-MM-DD string.
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return Date{}, err
	}
	return fromTime(t), nil
}

// AddDays returns the date n days later (n may be negative).
func (d Date) AddDays(n int) Date { return fromTime(d.t().AddDate(0, 0, n)) }

// Before reports whether d is strictly earlier than o.
func (d Date) Before(o Date) bool { return d.t().Before(o.t()) }
