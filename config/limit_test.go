package config

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestLimitValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		job   string
		limit Limit
		ok    bool
	}{
		"concurrency":      {"a", Limit{Concurrency: 2}, true},
		"rate":             {"a", Limit{Rate: 0.5}, true},
		"both":             {"a", Limit{Concurrency: 1, Rate: 10, Burst: 5}, true},
		"empty name":       {"", Limit{Concurrency: 1}, false},
		"negative conc":    {"a", Limit{Concurrency: -1}, false},
		"negative rate":    {"a", Limit{Rate: -1}, false},
		"nan rate":         {"a", Limit{Rate: math.NaN()}, false},
		"inf rate":         {"a", Limit{Rate: math.Inf(1)}, false},
		"negative burst":   {"a", Limit{Rate: 1, Burst: -1}, false},
		"nothing to limit": {"a", Limit{Burst: 3}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := Default()
			c.Limits = map[string]Limit{tc.job: tc.limit}
			err := c.Validate()
			if tc.ok && err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("Validate = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestPriorityAgingValidation(t *testing.T) {
	c := Default()
	c.PriorityAging = -time.Second
	if err := c.Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Validate = %v, want ErrInvalidConfig", err)
	}
	c.PriorityAging = time.Second
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}
