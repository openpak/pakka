// Package ops tracks service health without recording prompts, replies, or account data.
package ops

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

type sample struct {
	Calls, Failures int
	TotalMS, MaxMS  int64
}

type Monitor struct {
	routine               chan struct{}
	usage                 map[string]Usage
	conversations         map[[32]byte]spend
	sweep                 time.Time
	window                spend
	slots                 chan struct{}
	log                   *slog.Logger
	mu                    sync.Mutex
	models                map[string]sample
	peak, mirror, cleanup int
	last                  map[string]time.Time
}

func New(limit int, log *slog.Logger) *Monitor {
	return &Monitor{routine: make(chan struct{}, max(1, limit-1)), slots: make(chan struct{}, max(1, limit)), log: log, models: make(map[string]sample), last: make(map[string]time.Time)}
}

// Acquire shares the same budget across all profiles, including child clients.
// The caller's timeout includes time spent waiting.
func (m *Monitor) Acquire(ctx context.Context) (func(), error) {
	if m == nil {
		return func() {}, nil
	}
	select {
	case m.slots <- struct{}{}:
		m.mu.Lock()
		m.peak = max(m.peak, len(m.slots))
		m.mu.Unlock()
		return func() { <-m.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Monitor) Model(name string, elapsed time.Duration, failed bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.models[name]
	s.Calls++
	if failed {
		s.Failures++
	}
	s.TotalMS += elapsed.Milliseconds()
	s.MaxMS = max(s.MaxMS, elapsed.Milliseconds())
	m.models[name] = s
}

func (m *Monitor) MirrorFailure() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mirror++
	m.mu.Unlock()
}

func (m *Monitor) CleanupFailure() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.cleanup++
	m.mu.Unlock()
	m.log.Error("Pakka CLI session cleanup failed")
}

// Run sends only fixed category names and counts to the operations channel.
func (m *Monitor) Run(ctx context.Context, send func(string) error) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.report(now, send)
		}
	}
}

// report has a single caller. Never hold a request lock across network I/O.
func (m *Monitor) report(now time.Time, send func(string) error) {
	m.mu.Lock()
	models, peak, mirror, cleanup := m.models, m.peak, m.mirror, m.cleanup
	m.models = make(map[string]sample)
	m.peak, m.mirror, m.cleanup = len(m.slots), 0, 0
	m.mu.Unlock()
	failures := 0
	for _, s := range models {
		failures += s.Failures
	}
	m.log.Info("Pakka five-minute operations", "models", models, "peak_cli", peak, "mirror_failures", mirror, "cleanup_failures", cleanup)
	for _, event := range []struct {
		name             string
		count, threshold int
	}{
		{"AI requests", failures, 3}, {"news mirror operations", mirror, 1}, {"CLI session cleanups", cleanup, 1},
	} {
		if event.count < event.threshold {
			continue
		}
		m.log.Warn("Pakka failure threshold reached", "category", event.name, "count", event.count)
		if send == nil || now.Sub(m.last[event.name]) < 30*time.Minute {
			continue
		}
		if err := send(fmt.Sprintf("[Pakka] Failures in the past five minutes for %s — %d. Check service logs.", event.name, event.count)); err != nil {
			m.log.Warn("Pakka operations notice failed")
		} else {
			m.last[event.name] = now
		}
	}
}
