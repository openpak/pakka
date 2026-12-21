package ops

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"
)

// Usage contains aggregate counters only. No prompts, account IDs or responses.
type Usage struct {
	Calls, Failures, Escalations, EstimatedTokens, ReportedTokens, ReportedCalls, TotalMS, Refused, Hits int64
}
type budgetKey struct{}
type budget struct {
	mu           sync.Mutex
	used, limit  int
	conversation [32]byte
}
type spend struct {
	used  int
	until time.Time
}

var ErrBudget = errors.New("model work budget exhausted")

func Task(ctx context.Context, limit int, conversation string) context.Context {
	if ctx.Value(budgetKey{}) != nil {
		return ctx
	}
	b := &budget{limit: limit}
	if conversation != "" {
		b.conversation = sha256.Sum256([]byte(conversation))
	}
	return context.WithValue(ctx, budgetKey{}, b)
}
func (m *Monitor) Usage() map[string]Usage {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Usage{}
	for k, v := range m.usage {
		out[k] = v
	}
	return out
}
func (m *Monitor) Count(key string, delta Usage) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usage == nil {
		m.usage = map[string]Usage{}
	}
	u := m.usage[key]
	u.Calls += delta.Calls
	u.Failures += delta.Failures
	u.Escalations += delta.Escalations
	u.EstimatedTokens += delta.EstimatedTokens
	u.ReportedTokens += delta.ReportedTokens
	u.ReportedCalls += delta.ReportedCalls
	u.TotalMS += delta.TotalMS
	u.Refused += delta.Refused
	u.Hits += delta.Hits
	m.usage[key] = u
}

// Charge input plus an output allowance before invoking the CLI. Charge overruns
// after completion, so the next step cannot continue on exhausted headroom.
func (m *Monitor) Charge(ctx context.Context, n int, critical, overrun bool) error {
	if m == nil {
		return nil
	}
	b, _ := ctx.Value(budgetKey{}).(*budget)
	if b == nil {
		b = &budget{limit: 32000}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if now.After(m.window.until) {
		m.window = spend{until: now.Add(5 * time.Hour)}
	}
	if m.conversations == nil {
		m.conversations = map[[32]byte]spend{}
	}
	c := m.conversations[b.conversation]
	if now.After(c.until) {
		c = spend{until: now.Add(time.Hour)}
	}
	if !overrun && (b.used+n > b.limit || b.conversation != ([32]byte{}) && c.used+n > 96000 || !critical && m.window.used+n > 2000000) {
		return ErrBudget
	}
	if b.conversation != ([32]byte{}) {
		if len(m.conversations) >= 10000 || now.After(m.sweep) {
			m.sweep = now.Add(10 * time.Minute)
			for k, v := range m.conversations {
				if now.After(v.until) {
					delete(m.conversations, k)
				}
			}
			if _, ok := m.conversations[b.conversation]; !ok && len(m.conversations) >= 10000 {
				return ErrBudget
			}
		}
		c.used += n
		m.conversations[b.conversation] = c
	}
	b.used += n
	if !critical {
		m.window.used += n
	}
	return nil
}

func (m *Monitor) AcquireFor(ctx context.Context, critical bool) (func(), error) {
	if m == nil || critical || m.routine == nil {
		return m.Acquire(ctx)
	}
	select {
	case m.routine <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release, err := m.Acquire(ctx)
	if err != nil {
		<-m.routine
		return nil, err
	}
	return func() { release(); <-m.routine }, nil
}
