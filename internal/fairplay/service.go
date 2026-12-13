// SPDX-License-Identifier: AGPL-3.0-only
// Package fairplay owns the single-writer moderation queue. No model has access.
package fairplay

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"pakka/internal/store"
)

type Request struct {
	Op, Account, Actor, Title, Board, Session, ID, Reason, Action, Kind string
	Value                                                               int64
	Players                                                             []Player
}
type Player struct{ Account, Name string }
type Match struct {
	ID, Title, Fingerprint string
	At                     time.Time
	Players                []Player
}
type Note struct {
	At                    time.Time
	Actor, Action, Reason string
}
type Case struct {
	ID, Account, Title, Board, Kind, Evidence, Status, Reporter, Session string
	At, Last, Until                                                      time.Time
	Count                                                                int
	History                                                              []Note
}
type State struct {
	Cases   []Case
	Matches []Match
}
type Peer struct {
	ID, Title, Name string
	At              time.Time
}
type Response struct {
	Enforce, Hold, Restricted, Flag bool
	Cases                           []Case
	Peers                           []Peer
}
type sample struct {
	at    time.Time
	value int64
}
type Service struct {
	mu          sync.Mutex
	state       State
	doc         store.Doc
	ingest, web string
	enforce     bool
	now         func() time.Time
	previous    map[string]sample
}

func New(st *store.Store) (*Service, error) {
	ingest, web := os.Getenv("FAIRPLAY_INGEST_KEY"), os.Getenv("FAIRPLAY_WEB_KEY")
	if ingest == "" && web == "" {
		return nil, nil
	}
	if len(ingest) < 32 || len(web) < 32 || ingest == web || !st.Durable() {
		return nil, errors.New("fair play needs durable storage and two different keys of at least 32 bytes")
	}
	s := &Service{doc: st.Doc("fairplay-v1"), ingest: ingest, web: web, enforce: os.Getenv("FAIRPLAY_MODE") == "enforce", now: time.Now, previous: map[string]sample{}}
	if err := s.doc.Load(&s.state); err != nil {
		return nil, err
	}
	return s, nil
}

func id() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := []byte(r.Header.Get("Authorization"))
	if subtle.ConstantTimeCompare(auth, []byte("Bearer "+s.ingest))|subtle.ConstantTimeCompare(auth, []byte("Bearer "+s.web)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	var q Request
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", 400)
		return
	}
	key := s.ingest
	switch q.Op {
	case "queue", "review", "mine", "report", "appeal":
		key = s.web
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out, code := s.handle(q)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(out)
}

func (s *Service) handle(q Request) (Response, int) {
	now := s.now().UTC()
	out := Response{Enforce: s.enforce}
	q.Reason = strings.TrimSpace(q.Reason)
	if len(q.Reason) > 1000 || len(q.Board) > 128 || len(q.Title) > 128 || len(q.Account) > 128 || len(q.Actor) > 128 || len(q.Session) > 256 || len(q.Kind) > 48 {
		return out, 400
	}
	if q.Op == "queue" {
		out.Cases = s.state.Cases
		return out, 200
	}
	if q.Op == "excluded" {
		if s.enforce {
			for _, c := range s.state.Cases {
				if c.Status == "disqualify" && c.Until.After(now) {
					out.Cases = append(out.Cases, Case{Account: c.Account, Until: c.Until})
				}
			}
		}
		return out, 200
	}
	if q.Op == "match" {
		if len(q.Players) < 2 || len(q.Players) > 1024 || q.Title == "" || q.Session == "" {
			return out, 400
		}
		for _, p := range q.Players {
			if p.Account == "" || len(p.Account) > 128 || len(p.Name) > 120 {
				return out, 400
			}
		}
		slices.SortFunc(q.Players, func(a, b Player) int { return strings.Compare(a.Account, b.Account) })
		q.Players = slices.CompactFunc(q.Players, func(a, b Player) bool { return a.Account == b.Account })
		if len(q.Players) < 2 {
			return out, 400
		}
		fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(q.Session)))
		for _, m := range s.state.Matches {
			if m.Title == q.Title && m.Fingerprint == fingerprint && slices.Equal(m.Players, q.Players) && now.Sub(m.At) < time.Hour {
				return out, 200
			}
		}
		m := Match{id(), q.Title, fingerprint, now, q.Players}
		next := s.state
		next.Matches = []Match{m}
		for _, old := range s.state.Matches {
			if len(next.Matches) < 500 && now.Sub(old.At) < 7*24*time.Hour {
				next.Matches = append(next.Matches, old)
			}
		}
		return s.save(next, out)
	}
	if q.Op == "mine" || q.Op == "report" || q.Op == "appeal" || q.Op == "review" {
		if q.Actor == "" {
			return out, 400
		}
	}
	switch q.Op {
	case "mine", "report":
		for _, m := range s.state.Matches {
			if now.Sub(m.At) > 7*24*time.Hour || !slices.ContainsFunc(m.Players, func(p Player) bool { return p.Account == q.Actor }) {
				continue
			}
			for i, p := range m.Players {
				if p.Account == q.Actor {
					continue
				}
				token := fmt.Sprintf("%s:%d", m.ID, i)
				if q.Op == "mine" && len(out.Peers) < 100 {
					out.Peers = append(out.Peers, Peer{token, m.Title, p.Name, m.At})
				}
				if q.Op == "report" && token == q.ID && q.Reason != "" {
					daily := 0
					for _, c := range s.state.Cases {
						if c.Reporter == q.Actor && now.Sub(c.At) < 24*time.Hour {
							daily++
						}
						if daily >= 10 {
							return out, 429
						}
						if c.Reporter == q.Actor && c.Session == q.ID {
							return out, 409
						}
					}
					return s.add(Case{Kind: "player report", Account: p.Account, Title: m.Title, Reporter: q.Actor, Session: q.ID, Evidence: q.Reason}, out, now)
				}
			}
		}
		if q.Op == "report" {
			return out, 400
		}
		for _, c := range s.state.Cases {
			if c.Account == q.Actor && c.Until.After(now) && len(c.History) > 0 {
				status := c.Status
				if c.History[len(c.History)-1].Action == "appeal" {
					status += " (appeal pending)"
				}
				out.Cases = append(out.Cases, Case{ID: c.ID, Title: c.Title, Status: status, Until: c.Until, Kind: c.Kind})
			}
		}
		return out, 200
	case "review", "appeal":
		if q.Reason == "" {
			return out, 400
		}
		for i, c := range s.state.Cases {
			if c.ID != q.ID {
				continue
			}
			if len(c.History) >= 100 {
				return out, 409
			}
			if q.Op == "appeal" {
				if c.Account != q.Actor || !c.Until.After(now) || len(c.History) == 0 || c.History[len(c.History)-1].Action == "appeal" {
					return out, 403
				}
				q.Action = "appeal"
			} else {
				if c.Account == q.Actor {
					return out, 403
				}
				switch q.Action {
				case "dismiss", "restore":
					c.Until = time.Time{}
				case "restrict", "disqualify", "suspend":
					if !s.enforce {
						return out, 409
					}
					duration := map[string]time.Duration{"restrict": 24 * time.Hour, "disqualify": 7 * 24 * time.Hour, "suspend": 72 * time.Hour}
					c.Until = now.Add(duration[q.Action])
				case "uphold":
					if len(c.History) == 0 || c.History[len(c.History)-1].Action != "appeal" {
						return out, 409
					}
				default:
					return out, 400
				}
				if q.Action != "uphold" {
					c.Status = q.Action
				}
			}
			c.Last = now
			c.History = append(slices.Clone(c.History), Note{now, q.Actor, q.Action, q.Reason})
			next := s.state
			next.Cases = slices.Clone(next.Cases)
			next.Cases[i] = c
			return s.save(next, out)
		}
		return out, 404
	case "check":
		if q.Account == "" {
			return out, 400
		}
		for _, c := range s.state.Cases {
			if c.Account == q.Account && c.Until.After(now) && s.enforce {
				out.Restricted = out.Restricted || c.Status == "restrict" || c.Status == "suspend"
				out.Hold = out.Hold || c.Status == "disqualify" || c.Status == "suspend"
			}
		}
		reason, hard := s.detect(q, now)
		if reason == "" {
			return out, 200
		}
		out.Flag = true
		out.Hold = out.Hold || s.enforce && hard
		return s.add(Case{Account: q.Account, Title: q.Title, Board: q.Board, Kind: q.Kind, Evidence: reason, Session: q.Session}, out, now)
	}
	return out, 400
}

func (s *Service) detect(q Request, now time.Time) (string, bool) {
	switch q.Kind {
	case "ghost", "version":
		return q.Reason, false
	case "reward":
		if q.Reason != "" {
			return fmt.Sprintf("%s, delta %d", q.Reason, q.Value), false
		}
		if q.Value < 0 || q.Value > 1000 {
			return fmt.Sprintf("Unusual reward delta %d", q.Value), false
		}
	case "score", "rating":
		n, err := strconv.Atoi(q.Board)
		if q.Title == "mario-kart-8-deluxe" && err == nil {
			if n < 0 || n >= 192 || q.Value <= 0 || q.Value >= 300000 {
				return fmt.Sprintf("Outside Deluxe replay bounds, course %d, time %d ms", n, q.Value), true
			}
			if q.Value < 10000 {
				return fmt.Sprintf("Review fast course time %d ms", q.Value), false
			}
		}
		key := q.Account + "\x00" + q.Title + "\x00" + q.Board
		prev, ok := s.previous[key]
		if len(s.previous) >= 50000 {
			clear(s.previous)
		}
		s.previous[key] = sample{now, q.Value}
		if ok && now.Sub(prev.at) < 10*time.Minute && prev.value > 0 && q.Value >= 0 {
			if q.Kind == "rating" && q.Value > prev.value && q.Value-prev.value >= 1000 || q.Kind == "score" && q.Value/10 > prev.value || q.Title == "mario-kart-8-deluxe" && err == nil && q.Value < prev.value/2 {
				return fmt.Sprintf("Rapid change from %d to %d in %s", prev.value, q.Value, now.Sub(prev.at).Round(time.Second)), false
			}
		}
	}
	return "", false
}

func (s *Service) add(c Case, out Response, now time.Time) (Response, int) {
	next := s.state
	if c.Reporter == "" {
		for i, old := range next.Cases {
			if old.Account == c.Account && old.Title == c.Title && old.Board == c.Board && old.Kind == c.Kind && old.Status == "open" && now.Sub(old.Last) < 24*time.Hour {
				if old.Session != "" && old.Session == c.Session && old.Evidence == c.Evidence {
					return out, 200
				}
				old.History = append(slices.Clone(old.History), Note{old.Last, "Pakka", "observation", old.Evidence})
				if len(old.History) > 8 {
					old.History = old.History[len(old.History)-8:]
				}
				old.Count++
				old.Last = now
				old.Evidence = c.Evidence
				old.Session = c.Session
				next.Cases = slices.Clone(next.Cases)
				next.Cases[i] = old
				return s.save(next, out)
			}
		}
	}
	if len(next.Cases) >= 2000 {
		i := slices.IndexFunc(next.Cases, func(x Case) bool { return !x.Until.After(now) && now.Sub(x.Last) > 90*24*time.Hour })
		if i < 0 {
			return out, 503
		}
		next.Cases = slices.Delete(slices.Clone(next.Cases), i, i+1)
	}
	c.ID = id()
	c.Count = 1
	c.Status = "open"
	c.At = now
	c.Last = now
	next.Cases = append([]Case{c}, next.Cases...)
	return s.save(next, out)
}

func (s *Service) save(next State, out Response) (Response, int) {
	next.Matches = slices.DeleteFunc(slices.Clone(next.Matches), func(m Match) bool { return nowExpired(s.now(), m.At, 7) })
	next.Cases = slices.DeleteFunc(slices.Clone(next.Cases), func(c Case) bool { return nowExpired(s.now(), c.Last, 90) && !c.Until.After(s.now()) })
	if err := s.doc.Save(next); err != nil {
		return out, 503
	}
	s.state = next
	return out, 200
}

func nowExpired(now, at time.Time, days int) bool {
	return now.Sub(at) > time.Duration(days)*24*time.Hour
}

// Erase removes reports involving this account, staff attribution and shared
// snapshots. Removing a whole snapshot preserves the meaning of peer indices.
func (s *Service) Erase(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next State
	for _, c := range s.state.Cases {
		if c.Account == account || c.Reporter == account {
			continue
		}
		c.History = slices.Clone(c.History)
		for i, n := range c.History {
			if n.Actor == account {
				c.History[i].Actor = "removed"
				c.History[i].Reason = "removed"
			}
		}
		next.Cases = append(next.Cases, c)
	}
	for _, m := range s.state.Matches {
		if !slices.ContainsFunc(m.Players, func(p Player) bool { return p.Account == account }) {
			next.Matches = append(next.Matches, m)
		}
	}
	if err := s.doc.Save(next); err != nil {
		return err
	}
	s.state = next
	for k := range s.previous {
		if strings.HasPrefix(k, account+"\x00") {
			delete(s.previous, k)
		}
	}
	return nil
}
