package gokue_test

import (
	"errors"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2"
)

func TestParseCronNext(t *testing.T) {
	base := time.Date(2026, time.January, 30, 10, 17, 30, 0, time.UTC) // a Friday
	for _, tc := range []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", time.Date(2026, 1, 30, 10, 18, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 1, 30, 10, 30, 0, 0, time.UTC)},
		{"5 * * * *", time.Date(2026, 1, 30, 11, 5, 0, 0, time.UTC)},
		{"0 9 * * *", time.Date(2026, 1, 31, 9, 0, 0, 0, time.UTC)},
		{"0 9 * * mon-fri", time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC)},
		{"0 0 31 * *", time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)},
		{"0 0 29 feb *", time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)},
		{"30 6 1,15 * *", time.Date(2026, 2, 1, 6, 30, 0, 0, time.UTC)},
		{"0 0 13 * 5", time.Date(2026, 1, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 7)}, // 13th or a Friday
		{"0 12 * * 7", time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)},                  // 7 is Sunday
		{"10-20/5 10 * * *", time.Date(2026, 1, 30, 10, 20, 0, 0, time.UTC)},
		{"@hourly", time.Date(2026, 1, 30, 11, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)},
		{"@weekly", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"@monthly", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"@yearly", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		s, err := gokue.ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("ParseCron(%q): %v", tc.expr, err)
		}
		if got := s.Next(base); !got.Equal(tc.want) {
			t.Errorf("%q: Next = %v, want %v", tc.expr, got, tc.want)
		}
	}
}

func TestParseCronIn(t *testing.T) {
	lagos := time.FixedZone("WAT", 3600)
	s, err := gokue.ParseCronIn("0 9 * * *", lagos)
	if err != nil {
		t.Fatal(err)
	}
	got := s.Next(time.Date(2026, 1, 30, 7, 0, 0, 0, time.UTC))
	if want := time.Date(2026, 1, 30, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("Next = %v, want %v", got, want)
	}
	if _, err := gokue.ParseCronIn("* * * * *", nil); !errors.Is(err, gokue.ErrInvalidSchedule) {
		t.Fatalf("nil location: %v", err)
	}
}

func TestParseCronInvalid(t *testing.T) {
	for _, expr := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "x * * * *", "* * * foo *"} {
		if _, err := gokue.ParseCron(expr); !errors.Is(err, gokue.ErrInvalidSchedule) {
			t.Errorf("ParseCron(%q) = %v, want ErrInvalidSchedule", expr, err)
		}
	}
	if s, _ := gokue.ParseCron("0 0 30 2 *"); !s.Next(time.Now()).IsZero() {
		t.Error("Feb 30 should never run")
	}
}

func TestEvery(t *testing.T) {
	s, err := gokue.Every(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 30, 10, 17, 30, 0, time.UTC)
	if got := s.Next(base); !got.Equal(time.Date(2026, 1, 30, 10, 18, 0, 0, time.UTC)) {
		t.Fatalf("Next = %v", got)
	}
	if got := s.Next(time.Date(2026, 1, 30, 10, 18, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 1, 30, 10, 19, 0, 0, time.UTC)) {
		t.Fatalf("Next on a boundary = %v", got)
	}
	for _, d := range []time.Duration{0, -time.Second, time.Microsecond} {
		if _, err := gokue.Every(d); !errors.Is(err, gokue.ErrInvalidSchedule) {
			t.Errorf("Every(%v) = %v", d, err)
		}
	}
}
