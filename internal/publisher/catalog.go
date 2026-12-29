// SPDX-License-Identifier: AGPL-3.0-only

package publisher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"pakka/internal/eshop"
	"pakka/internal/store"
)

// CatalogUpdates runs on the single publisher host. Only the version
// high-water marks and delivery metadata survive a restart.
type CatalogUpdates struct {
	sink   *Fluxer
	doc    store.Doc
	redact func(string) string
}
type catalogState struct {
	Versions map[string]uint32
	Pending  string
	Proposed map[string]uint32 `json:",omitempty"`
	Message  string
}

// NewCatalogUpdates selects the eShop source before starting either poller.
func (s *Service) NewCatalogUpdates(getenv func(string) string, base string, redact func(string) string) (*CatalogUpdates, error) {
	source := strings.TrimSpace(getenv("PAKKA_FLUXER_ESHOP_SOURCE"))
	if source == "" || source == "discord" {
		return nil, nil
	}
	s.catalogUpdates = true
	if source != "catalog" || base == "" || redact == nil || s.cfg.Store.Backend() == "memory" {
		return nil, errors.New("expected catalog source, store API and durable storage")
	}
	f, err := s.newFluxer(getenv, "catalog", true)
	if err != nil {
		return nil, err
	}
	if f == nil || f.eshopRole == "" {
		return nil, errors.New("catalog updates require a verified eShop subscription")
	}
	key := sha256.Sum256([]byte(f.endpoint + "|" + f.guild + "|" + base))
	return &CatalogUpdates{sink: f, redact: redact, doc: s.cfg.Store.Doc(fmt.Sprintf("fluxer-catalog-%x", key[:12]))}, nil
}

func (c *CatalogUpdates) Run(ctx context.Context, catalog eshop.Catalog, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := c.poll(ctx, catalog); err != nil && ctx.Err() == nil {
			c.sink.service.log.Error("Community eShop catalog poll failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *CatalogUpdates) poll(ctx context.Context, catalog eshop.Catalog) error {
	f := c.sink
	s := f.service
	if s.Killed() || !s.cfg.Categories[CatAnnounce] {
		return nil
	}
	var last catalogState
	if err := c.doc.Load(&last); err != nil {
		return err
	}
	if last.Pending != "" {
		return errors.New("unconfirmed eShop delivery, reconcile before publishing")
	}
	titles, err := catalog.Titles(ctx)
	if err != nil {
		return errors.New("eShop catalog unavailable")
	}
	current := map[string]eshop.Title{}
	for _, t := range titles {
		if !t.Published {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(t.TitleID))
		if _, duplicate := current[id]; id == "" || duplicate {
			return errors.New("ambiguous eShop title ID")
		}
		current[id] = t
	}
	if len(current) == 0 {
		return errors.New("empty published eShop catalog")
	}
	next := catalogState{Versions: maps.Clone(last.Versions), Message: last.Message}
	if next.Versions == nil {
		next.Versions = map[string]uint32{}
	}
	var updates []eshop.Title
	hash := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(current)) {
		t := current[id]
		old, known := last.Versions[id]
		if known && t.Version <= old {
			continue
		}
		next.Versions[id] = t.Version
		if !known {
			continue
		}
		// Only public catalog facts enter the template. Never pass raw
		// release notes, private metadata or fallback title IDs to the channel.
		name := c.catalogFact(t.Name, "An app")
		if strings.EqualFold(name, id) {
			name = "An app"
		}
		updates = append(updates, eshop.Title{
			TitleID: id, Name: name,
			VersionLabel: c.catalogFact(t.VersionLabel, ""),
			Changelog:    c.shopChanges(t.Changelog),
		})
		fmt.Fprintf(hash, "%q:%d\n", id, t.Version)
	}
	if last.Versions == nil {
		if err := f.checkDestination(ctx); err != nil {
			return err
		}
		if _, err := f.subscriptionIDs(ctx, []string{"eShop"}); err != nil {
			return err
		}
		if err := c.doc.Save(next); err != nil {
			return err
		}
		s.log.Info("Community eShop catalog baseline saved", "titles", len(current))
		return nil
	}
	if len(updates) == 0 {
		if len(next.Versions) != len(last.Versions) {
			return c.doc.Save(next)
		}
		return nil
	}
	text := eshop.UpdateAnnouncement(updates)
	if !isEshopUpdate(text) {
		return errors.New("unexpected eShop update template")
	}
	key := fmt.Sprintf("catalog:%s:%x", f.channel, hash.Sum(nil))
	entry := AuditEntry{Actor: "system", Category: CatAnnounce, Tool: "fluxer.eshop", EventID: key, Event: "attempt"}
	if err := s.audit.Record(entry); err != nil {
		return err
	}
	reserved := false
	receipt, err := f.deliver(ctx, PublicAnnouncement{Text: text}, updateReceipt{}, false, []string{"eShop"}, key, func() error {
		hold := last
		hold.Pending = key
		hold.Proposed = next.Versions
		if err := c.doc.Save(hold); err != nil {
			return err
		}
		reserved = true
		return nil
	})
	if err != nil {
		if reserved && definiteRejection(err) {
			err = errors.Join(err, c.doc.Save(last))
		}
		entry.Event = "failed"
		return errors.Join(err, s.audit.Record(entry))
	}
	next.Message = receipt.Message
	if err := c.doc.Save(next); err != nil {
		return err
	}
	entry.Event = "published"
	entry.Detail = receipt.Message
	return s.audit.Record(entry)
}

// Catalogue metadata can contain release links and technical diagnostics.
// Only the fixed OpenPak link generated by the template belongs in Updates.
var unsafeCatalogText = regexp.MustCompile(`(?i)(?:[a-f0-9]{16}|://|[a-z0-9-]+\.[a-z]{2,}\b|(?:secret|password|token|key)\s*[:=]|/(?:etc|home|var|srv|opt)/|\b(?:nex|npln|bcat|boss|datastore|playlog|switch-nexd|nx-baas|bcatserve|nn-account|shop-core|4tu|ryujinx|citron|cemu|dolphin|eden|dns_mitm|ssl_mitm|hle|lle)\b)`)

// Skip changelog preambles, version headings and configuration samples.
// Stop at the next release rather than attributing older changes to this one.
var releaseHeading = regexp.MustCompile(`(?i)^(?:version +)?v?\d+(?:\.\d+)+(?:[-+][\w.-]+)?(?:\s+[-(].*\d{4}.*)?$`)
var releaseNoise = regexp.MustCompile(`(?i)^(?:all notable changes|the format is based on|this project adheres to|full changelog|[\w.-]+\s*=|(?:added|fixed|changed|removed|changes|changelog|what.s new|what.s changed|release notes|bug fixes):?$)`)

func (c *CatalogUpdates) shopChanges(s string) string {
	version := false
	fence := ""
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:3]
			continue
		}
		line = strings.TrimSpace(strings.ReplaceAll(line, "**", ""))
		if releaseHeading.MatchString(strings.Trim(line, "# []")) {
			if version {
				return ""
			}
			version = true
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") || strings.ContainsAny(line, "[]`") {
			continue
		}
		line = strings.TrimLeft(line, "- •*= ")
		if len(line) <= 3 || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "//") || releaseNoise.MatchString(line) || strings.HasSuffix(line, ":") {
			continue
		}
		if text := c.catalogFact(eshop.ChangelogExcerpt(line), ""); text != "" {
			return text
		}
	}
	return ""
}

func (c *CatalogUpdates) catalogFact(value, fallback string) string {
	clean, err := cleanFact("catalog", value)
	if err != nil || clean == "" || len(clean) > 160 ||
		c.redact(clean) != clean || strings.ContainsAny(clean, "<>`[]*|\\") ||
		strings.ContainsFunc(clean, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) ||
		unsafeCatalogText.MatchString(clean) {
		return fallback
	}
	return clean
}
