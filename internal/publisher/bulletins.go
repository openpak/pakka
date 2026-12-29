// SPDX-License-Identifier: AGPL-3.0-only

package publisher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

// ConfigureBulletins runs before the publisher starts serving requests. A
// bad native configuration must not send a reviewed draft to legacy chat.
func (s *Service) ConfigureBulletins(getenv func(string) string) error {
	mode := strings.TrimSpace(getenv("PAKKA_COMMUNITY_BULLETIN_TARGET"))
	if mode == "" || mode == "chat" {
		s.bulletins = nil
		return nil
	}
	s.bulletins = &bulletinPublisher{}
	if s.cfg.Store.Backend() == "memory" {
		return errors.New("Fluxer bulletins require persistent storage")
	}
	if mode != "fluxer" {
		return errors.New("unknown Community bulletin target")
	}
	f, err := s.newFluxer(getenv, "bulletins", true)
	if err != nil {
		return err
	}
	if f == nil || !validSnowflake(f.guild) {
		return errors.New("Fluxer bulletins require a guild and Updates channel")
	}
	s.bulletins.sink = f
	return nil
}

type bulletinPublisher struct {
	mu   sync.Mutex
	sink *Fluxer
}

func (s *Service) BulletinsEnabled() bool {
	if s.bulletins != nil {
		return s.bulletins.sink != nil
	}
	return s.cfg.ChatURL != "" && s.cfg.ChatKey != ""
}

func (s *Service) bulletinTarget() string {
	if s.bulletins == nil || s.bulletins.sink == nil {
		return ""
	}
	f := s.bulletins.sink
	return fmt.Sprintf("%s · guild %s · interests %t", f.endpoint, f.guild, f.scope == "interests")
}

func bulletinText(a Action) string { return "## " + a.Title + "\n\n" + a.Body }

func (b *bulletinPublisher) audience(a Action) []string {
	if a.Revision == 1 && b.sink.scope == "interests" {
		return announcementInterests(bulletinText(a))
	}
	return nil
}

func (b *bulletinPublisher) validText(a Action) bool {
	text := bulletinText(a)
	if b.sink == nil {
		return false
	}
	extra := 0
	if count := len(b.audience(a)); count > 0 {
		extra = 1 + 25*count
	}
	return !strings.ContainsAny(a.Title, "\r\n") && !strings.Contains(text, "<@") && !strings.Contains(text, "<#") && utf8.RuneCountInString(text)+extra <= 4000
}

// One durable record per bulletin. A lost POST response is ambiguous even
// with a deterministic nonce. Never issue a second create on that evidence.
type bulletinReceipt struct {
	Revision                 int
	Message, Digest, Pending string
}

func (b *bulletinPublisher) publish(ctx context.Context, a Action) (Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f := b.sink
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(f.endpoint+"/"+a.Bulletin)))
	doc := f.service.cfg.Store.Doc("fluxer-bulletin-" + key)
	var last bulletinReceipt
	if err := doc.Load(&last); err != nil {
		return Result{}, err
	}
	text := bulletinText(a)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	result := func(id string) Result {
		return Result{Status: "published", Refs: map[string]string{"event": a.EventID, "post": id}}
	}
	if last.Pending != "" && (last.Message == "" || last.Pending != digest) {
		return Result{}, errors.New("unconfirmed Fluxer bulletin, reconcile before publishing")
	}
	if last.Revision > 0 && !validSnowflake(last.Message) {
		return Result{}, errors.New("invalid bulletin receipt")
	}
	if last.Revision == a.Revision && last.Digest == digest && last.Pending == "" {
		return result(last.Message), nil
	}
	if last.Revision+1 != a.Revision {
		return Result{}, errors.New("conflicting Fluxer bulletin revision")
	}
	reserved := false
	reserve := func() error {
		next := last
		next.Pending = digest
		if err := doc.Save(next); err != nil {
			return err
		}
		reserved = true
		return nil
	}
	receipt, err := f.deliver(ctx, PublicAnnouncement{Text: text}, updateReceipt{Message: last.Message}, last.Revision > 0, b.audience(a), "bulletin:"+key, reserve)
	if err != nil {
		// Only definite rejections release the reservation. A repeat PATCH of
		// identical content is safe when we already know the destination ID.
		if reserved && last.Pending == "" && definiteRejection(err) {
			err = errors.Join(err, doc.Save(last))
		}
		return Result{}, err
	}
	if err := doc.Save(bulletinReceipt{Revision: a.Revision, Message: receipt.Message, Digest: digest}); err != nil {
		return Result{}, err
	}
	return result(receipt.Message), nil
}

func definiteRejection(err error) bool {
	var status fluxerRejection
	if errors.As(err, &status) {
		switch int(status) {
		case 400, 401, 403, 404, 413, 415, 422, 429:
			return true
		}
	}
	return false
}
