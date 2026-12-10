package gokue

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidSchedule is returned by ParseCron for an expression it cannot
// parse and by Every for a non-positive interval.
var ErrInvalidSchedule = errors.New("invalid schedule")

// Schedule decides when a recurring job runs next.
type Schedule interface {
	// Next returns the first run time strictly after t, or the zero time if
	// there is none.
	Next(t time.Time) time.Time
}

// Every returns a Schedule that runs every d, aligned to multiples of d
// since the Unix epoch, so all processes using it agree on the run times.
// d is truncated to whole milliseconds and must be at least one.
func Every(d time.Duration) (Schedule, error) {
	d = d.Truncate(time.Millisecond)
	if d <= 0 {
		return nil, fmt.Errorf("%w: interval must be at least 1ms", ErrInvalidSchedule)
	}
	return every(d), nil
}

type every time.Duration

func (e every) Next(t time.Time) time.Time {
	d := time.Duration(e)
	return t.Truncate(d).Add(d)
}

// cronSchedule is a parsed five-field cron expression.
type cronSchedule struct {
	minute, hour, dom, month, dow uint64 // bit sets
	domStar, dowStar              bool
	loc                           *time.Location
}

// ParseCron parses a standard five-field cron expression, "minute hour
// day-of-month month day-of-week", evaluated in UTC. Fields accept *,
// numbers, ranges (1-5), steps (*/15, 0-30/10) and comma lists; months and
// weekdays also accept three-letter names (jan, mon), and Sunday is 0 or 7.
// When both day fields are restricted, a day matching either runs, as in
// cron. The descriptors @yearly (@annually), @monthly, @weekly, @daily
// (@midnight) and @hourly are also accepted.
func ParseCron(expr string) (Schedule, error) {
	return ParseCronIn(expr, time.UTC)
}

// ParseCronIn is ParseCron evaluated in loc.
func ParseCronIn(expr string, loc *time.Location) (Schedule, error) {
	if loc == nil {
		return nil, fmt.Errorf("%w: nil location", ErrInvalidSchedule)
	}
	switch strings.TrimSpace(expr) {
	case "@yearly", "@annually":
		expr = "0 0 1 1 *"
	case "@monthly":
		expr = "0 0 1 * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@hourly":
		expr = "0 * * * *"
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: %q needs 5 fields, has %d", ErrInvalidSchedule, expr, len(fields))
	}
	s := &cronSchedule{loc: loc}
	var err error
	parsers := []struct {
		dst      *uint64
		min, max int
		names    []string
	}{
		{&s.minute, 0, 59, nil},
		{&s.hour, 0, 23, nil},
		{&s.dom, 1, 31, nil},
		{&s.month, 1, 12, []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
		{&s.dow, 0, 7, []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
	}
	for i, p := range parsers {
		if *p.dst, err = parseField(fields[i], p.min, p.max, p.names); err != nil {
			return nil, fmt.Errorf("%w: %q: %v", ErrInvalidSchedule, expr, err)
		}
	}
	if s.dow&(1<<7) != 0 {
		s.dow |= 1 // 7 is Sunday too
	}
	s.domStar = strings.HasPrefix(fields[2], "*")
	s.dowStar = strings.HasPrefix(fields[4], "*")
	return s, nil
}

func parseField(field string, min, max int, names []string) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		rangePart, step := part, 1
		if i := strings.IndexByte(part, '/'); i >= 0 {
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("bad step in %q", part)
			}
			rangePart, step = part[:i], n
		}
		lo, hi := min, max
		switch {
		case rangePart == "*":
		case strings.Contains(rangePart, "-"):
			a, b, _ := strings.Cut(rangePart, "-")
			var err error
			if lo, err = fieldValue(a, names, min); err != nil {
				return 0, err
			}
			if hi, err = fieldValue(b, names, min); err != nil {
				return 0, err
			}
		default:
			v, err := fieldValue(rangePart, names, min)
			if err != nil {
				return 0, err
			}
			lo, hi = v, v
			if step > 1 { // "5/15" means 5-max/15
				hi = max
			}
		}
		if lo < min || hi > max || lo > hi {
			return 0, fmt.Errorf("%q is out of range %d-%d", part, min, max)
		}
		for v := lo; v <= hi; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

func fieldValue(s string, names []string, min int) (int, error) {
	for i, name := range names {
		if strings.EqualFold(s, name) {
			return i + min, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad value %q", s)
	}
	return v, nil
}

// Next returns the first matching minute after t, searching up to five
// years ahead.
func (s *cronSchedule) Next(t time.Time) time.Time {
	t = t.In(s.loc).Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		switch {
		case s.month&(1<<uint(t.Month())) == 0:
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.loc)
		case !s.dayMatches(t):
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.loc)
		case s.hour&(1<<uint(t.Hour())) == 0:
			t = t.Truncate(time.Hour).Add(time.Hour)
		case s.minute&(1<<uint(t.Minute())) == 0:
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

func (s *cronSchedule) dayMatches(t time.Time) bool {
	dom := s.dom&(1<<uint(t.Day())) != 0
	dow := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domStar || s.dowStar {
		return dom && dow
	}
	return dom || dow
}
