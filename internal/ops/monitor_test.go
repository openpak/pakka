package ops

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestBudgetAndTimeout(t *testing.T) {
	m := New(1, slog.Default())
	release, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	release()
	release, err = m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if m.peak != 1 {
		t.Fatalf("peak=%d", m.peak)
	}
}

func TestAlertThresholdsAndCooldown(t *testing.T) {
	m := New(2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now()
	var sent []string
	send := func(s string) error { sent = append(sent, s); return nil }
	m.Model("test-profile", time.Second, false)
	m.Model("test-profile", 2*time.Second, true)
	if s := m.models["test-profile"]; s.Calls != 2 || s.TotalMS != 3000 || s.MaxMS != 2000 || s.Failures != 1 {
		t.Fatal(s)
	}
	m.report(now, send)
	if len(sent) != 0 || len(m.models) != 0 {
		t.Fatal("unexpected report")
	}
	for _, delay := range []time.Duration{0, 5 * time.Minute, 30 * time.Minute} {
		for range 3 {
			m.Model("test-profile", time.Second, true)
		}
		m.MirrorFailure()
		m.CleanupFailure()
		m.report(now.Add(delay), send)
	}
	if len(sent) != 6 || strings.Contains(strings.Join(sent, " "), "test-profile") {
		t.Fatalf("notices: %v", sent)
	}
}
