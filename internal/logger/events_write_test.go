package logger

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLogHelpersWrite(t *testing.T) {
	var buf bytes.Buffer
	l, closer := NewLogger(&buf)
	l.Warn("warned", "k", "v")
	LogJobAbandoned(l, "job-a", 2, ReasonDispatcherShutdown, time.Millisecond)
	LogCloseComplete(l, "drain", time.Millisecond, errors.New("close timed out"))
	LogJobCancelled(l, "job-c", 1)
	LogResize(l, 4)
	LogJobCancelled(nil, "job-c", 1)
	LogResize(nil, 4)
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"warned", string(EventJobAbandoned), string(EventCloseCompleted),
		"close timed out", string(EventJobCancelled), string(EventResized),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
