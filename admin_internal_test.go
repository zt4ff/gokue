package gokue

import (
	"errors"
	"net/http"
	"testing"
)

func TestAdminStatusFallbacks(t *testing.T) {
	if got := adminStatus(ErrNilQueue); got != http.StatusServiceUnavailable {
		t.Errorf("adminStatus(ErrNilQueue) = %d, want 503", got)
	}
	if got := adminStatus(errors.New("boom")); got != http.StatusInternalServerError {
		t.Errorf("adminStatus(other) = %d, want 500", got)
	}
}
