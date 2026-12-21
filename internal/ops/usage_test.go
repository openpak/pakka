package ops

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBudgetIsolation(t *testing.T) {
	m := New(2, nil)
	ctx := Task(context.Background(), 32000, "a")
	if m.Charge(ctx, 32000, false, false) != nil || !errors.Is(m.Charge(Task(ctx, 48000, ""), 1, true, false), ErrBudget) {
		t.Fatal("nested task reset")
	}
	if m.Charge(Task(context.Background(), 70000, "a"), 64000, true, false) != nil || m.Charge(Task(context.Background(), 10, "a"), 1, true, false) != ErrBudget {
		t.Fatal("conversation cap")
	}
	m.window.used = 2000000
	if m.Charge(context.Background(), 1, false, false) != ErrBudget || m.Charge(context.Background(), 1, true, false) != nil {
		t.Fatal("critical reserve")
	}
	release, _ := m.AcquireFor(context.Background(), false)
	defer release()
	timed, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := m.AcquireFor(timed, false); err == nil {
		t.Fatal("routine used reserve")
	}
	timed2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	release2, err := m.AcquireFor(timed2, true)
	if err != nil {
		t.Fatal(err)
	}
	release2()
}

func TestStandaloneCallsDoNotShareConversation(t *testing.T) {
	m := New(2, nil)
	for range 6 {
		if err := m.Charge(context.Background(), 24000, true, false); err != nil {
			t.Fatal(err)
		}
		if err := m.Charge(Task(context.Background(), 48000, ""), 24000, true, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.conversations) != 0 {
		t.Fatal("unscoped charges attributed to a conversation")
	}
	if m.Charge(context.Background(), 32001, true, false) != ErrBudget {
		t.Fatal("per-call limit lost")
	}
}
