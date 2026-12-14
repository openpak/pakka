package chat

import (
	"maps"
	"sync"
	"time"

	"pakka/internal/store"
)

// NoticeVersion identifies the data-use notice text players accept. Bump it
// when the wording changes so everyone is asked again.
const NoticeVersion = "2026-12-13"

// Consents records, per account, which notice version was accepted.
type Consents struct {
	mu  sync.Mutex
	doc store.Doc
	on  bool
	m   map[string]consent
}

type consent struct {
	Version string    `json:"version"`
	At      time.Time `json:"at"`
}

// NewConsents loads consents from st (nil = memory only).
func NewConsents(st *store.Store) (*Consents, error) {
	c := &Consents{m: map[string]consent{}}
	if st.Durable() {
		c.doc, c.on = st.Doc("chat-consent"), true
		if err := c.doc.Load(&c.m); err != nil {
			return nil, err
		}
		if c.m == nil {
			c.m = map[string]consent{}
		}
	}
	return c, nil
}

// Accepted reports whether account accepted the current notice.
func (c *Consents) Accepted(account string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[account].Version == NoticeVersion
}

// Accept stores account's acceptance of the current notice.
func (c *Consents) Accept(account string) error {
	return c.update(account, true)
}

// Withdraw revokes consent in memory even if the caller must retry persistence.
func (c *Consents) Withdraw(account string) error {
	return c.update(account, false)
}

func (c *Consents) update(account string, accept bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := maps.Clone(c.m)
	if accept {
		next[account] = consent{Version: NoticeVersion, At: time.Now().UTC()}
	} else {
		delete(next, account)
		delete(c.m, account)
	}
	if c.on {
		if err := c.doc.Save(next); err != nil {
			return err
		}
	}
	c.m = next
	return nil
}
