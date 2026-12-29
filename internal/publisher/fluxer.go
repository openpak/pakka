package publisher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"pakka/internal/store"
)

// PublicAnnouncement is an already published Pakka post from a checked public
// source. This sink is deliberately absent from the model and draft tools.
type PublicAnnouncement struct {
	Edited bool
	ID     uint64
	Text   string
	Art    *AnnouncementArt
}

// Read is lazy so polling an unchanged feed never fetches a signed URL.
type AnnouncementArt struct {
	ID   string
	Read func(context.Context) ([]byte, string, error)
}

type updateReceipt struct {
	Message string
	Digest  string
	Art     string
}

// Fluxer mirrors a single public feed to a single provisioned Updates channel.
// One writer per feed. No credentials or message content enter the cursor.
type Fluxer struct {
	service                         *Service
	client                          http.Client
	endpoint, channel, token        string
	cursor, receipts                store.Doc
	guild, eshopRole, guildEndpoint string
	scope                           string
}

func (s *Service) NewFluxer(getenv func(string) string, source string) (*Fluxer, error) {
	return s.newFluxer(getenv, source, false)
}

func (s *Service) newFluxer(getenv func(string) string, source string, native bool) (*Fluxer, error) {
	origin := strings.TrimRight(strings.TrimSpace(getenv("PAKKA_FLUXER_ORIGIN")), "/")
	channel := strings.TrimSpace(getenv("PAKKA_FLUXER_UPDATES_CHANNEL"))
	token := strings.TrimSpace(getenv("PAKKA_FLUXER_BOT_TOKEN"))
	role := strings.TrimSpace(getenv("PAKKA_FLUXER_ESHOP_ROLE"))
	guild := strings.TrimSpace(getenv("PAKKA_FLUXER_GUILD"))
	scope := strings.TrimSpace(getenv("PAKKA_FLUXER_UPDATES_SCOPE"))
	if (scope != "" && scope != "eshop" && scope != "interests") || scope != "" && role == "" || role != "" && (!validSnowflake(guild) || !validSnowflake(role) || role == guild) {
		return nil, errors.New("invalid Fluxer eShop subscription configuration")
	}
	if origin == "" && channel == "" && token == "" && role == "" {
		return nil, nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host ||
		!validSnowflake(channel) || (!native && !validSnowflake(source)) || token == "" || strings.ContainsAny(token, " \t\r\n") || s.cfg.Store == nil {
		return nil, errors.New("Fluxer requires an HTTPS origin, bot token, updates and source channel IDs and durable storage")
	}
	keyInput := origin + "/" + channel + "/" + source
	if scope != "" {
		keyInput += "/" + scope
	}
	key := sha256.Sum256([]byte(keyInput))
	return &Fluxer{
		service: s, channel: channel, token: token,
		guild: guild, eshopRole: role, guildEndpoint: origin + "/api/v1/guilds/" + guild, scope: scope,
		endpoint: origin + "/api/v1/channels/" + channel,
		client:   http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		receipts: s.cfg.Store.Doc(fmt.Sprintf("fluxer-receipts-%x", key[:12])),
		cursor:   s.cfg.Store.Doc(fmt.Sprintf("fluxer-updates-%x", key[:12])),
	}, nil
}

func validSnowflake(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}

// Sync silently baselines the first snapshot, then checkpoints each confirmed
// delivery. Stop at the first failure so later messages cannot overtake it.
func (f *Fluxer) Sync(ctx context.Context, posts []PublicAnnouncement) error {
	if f.service.Killed() || !f.service.cfg.Categories[CatAnnounce] {
		return nil
	}
	var last *uint64
	if err := f.cursor.Load(&last); err != nil {
		return err
	}
	sort.SliceStable(posts, func(i, j int) bool { return posts[i].ID < posts[j].ID })
	if last == nil {
		var newest uint64
		if len(posts) > 0 {
			newest = posts[len(posts)-1].ID
		}
		if f.eshopRole != "" {
			if err := f.checkDestination(ctx); err != nil {
				return err
			}
			if _, err := f.subscriptionIDs(ctx, []string{"eShop"}); err != nil {
				return err
			}
		}
		if err := f.cursor.Save(newest); err != nil {
			return err
		}
		if f.service.log != nil {
			f.service.log.Info("Community Updates baseline saved", "scope", f.scope, "eshop_subscription", f.eshopRole != "")
		}
		return nil
	}
	receipts := map[uint64]updateReceipt{}
	if err := f.receipts.Load(&receipts); err != nil {
		return err
	}
	if receipts == nil {
		return errors.New("invalid Fluxer receipt store")
	}
	// New announcements take priority over edits. A broken image or a removed
	// destination must not stop subsequent announcements from reaching players.
	prior := *last
	var failures error
	for _, edit := range []bool{false, true} {
		var previous uint64
		for _, p := range posts {
			if f.scope != "" && !isEshopUpdate(p.Text) && (f.scope != "interests" || len(announcementInterests(p.Text)) == 0) {
				continue
			}
			if p.ID == previous || (p.ID <= prior) != edit {
				continue
			}
			previous = p.ID
			// Remember skipped Discord copies across restarts and rollback.
			// Still reconcile edits to messages mirrored before the switch.
			if !edit && f.service.catalogUpdates && isEshopUpdate(p.Text) {
				if err := f.cursor.Save(p.ID); err != nil {
					return err
				}
				continue
			}
			old, known := receipts[p.ID]
			if edit && !known {
				continue
			}
			// Recover an interrupted cursor write after a confirmed POST.
			if !edit && known {
				if err := f.cursor.Save(p.ID); err != nil {
					return err
				}
				continue
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(p.Text)))
			art := ""
			if p.Art != nil {
				art = p.Art.ID
			}
			if edit && old.Digest == digest && old.Art == art {
				continue
			}
			if f.service.Killed() {
				return ErrKilled
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			tool := "fluxer.updates"
			if edit {
				tool += ".edit"
			}
			e := AuditEntry{Actor: "system", Category: CatAnnounce, Tool: tool, EventID: fmt.Sprintf("fluxer:%s:%d", f.channel, p.ID), Event: "attempt"}
			if err := f.service.audit.Record(e); err != nil {
				return err
			}
			updated, err := f.send(ctx, p, old, edit)
			if err != nil {
				e.Event = "failed"
				e.Detail = err.Error()
				if auditErr := f.service.audit.Record(e); auditErr != nil {
					return auditErr
				}
				if !edit {
					return err
				}
				failures = errors.Join(failures, err)
				continue
			}
			updated.Digest = digest
			receipts[p.ID] = updated
			if len(receipts) > 100 {
				min := p.ID
				for id := range receipts {
					if id < min {
						min = id
					}
				}
				delete(receipts, min)
			}
			e.Event = "published"
			auditErr := f.service.audit.Record(e)
			if err := f.receipts.Save(receipts); err != nil {
				return err
			}
			if !edit {
				if err := f.cursor.Save(p.ID); err != nil {
					return err
				}
			}
			if auditErr != nil {
				return auditErr
			}
		}
	}
	return failures
}

func (f *Fluxer) send(ctx context.Context, p PublicAnnouncement, old updateReceipt, edit bool) (updateReceipt, error) {
	var names []string
	if !edit && !p.Edited && f.eshopRole != "" && isEshopUpdate(p.Text) {
		names = []string{"eShop"}
	} else if !edit && !p.Edited && f.scope == "interests" {
		names = announcementInterests(p.Text)
	}
	return f.deliver(ctx, p, old, edit, names, fmt.Sprintf("%s:%d", f.channel, p.ID), nil)
}

// The bulletin sender reserves its revision only after the destination and payload pass validation.
func (f *Fluxer) deliver(ctx context.Context, p PublicAnnouncement, old updateReceipt, edit bool, names []string, nonceKey string, reserve func() error) (updateReceipt, error) {
	if strings.TrimSpace(p.Text) == "" || utf8.RuneCountInString(p.Text) > 4000 || strings.Contains(p.Text, "<@") || strings.Contains(p.Text, "<#") || edit && !validSnowflake(old.Message) {
		return old, errors.New("invalid Fluxer announcement")
	}
	if err := f.checkDestination(ctx); err != nil {
		return old, err
	}
	method, path := http.MethodPost, "/messages"
	allowed := map[string]any{"parse": []string{}, "replied_user": false}
	content := p.Text
	if len(names) > 0 {
		ids, err := f.subscriptionIDs(ctx, names)
		if err != nil {
			return old, err
		}
		content += "\n\n<@&" + strings.Join(ids, "> <@&") + ">"
		if utf8.RuneCountInString(content) > 4000 {
			return old, errors.New("Fluxer announcement exceeds limit with role mentions")
		}
		allowed["roles"] = ids
	}
	payload := map[string]any{"content": content, "allowed_mentions": allowed}
	if edit {
		method, path = http.MethodPatch, path+"/"+old.Message
	} else {
		hash := sha256.Sum256([]byte(nonceKey))
		payload["nonce"] = fmt.Sprintf("%x", hash[:12])
	}
	var art []byte
	var kind string
	next := old
	if p.Art == nil && old.Art != "" {
		payload["attachments"] = []string{}
		next.Art = ""
	} else if p.Art != nil && p.Art.ID != old.Art {
		if !validSnowflake(p.Art.ID) || p.Art.Read == nil {
			return old, errors.New("invalid announcement attachment")
		}
		data, format, err := p.Art.Read(ctx)
		if err == nil && len(data) > 0 && len(data) <= 4<<20 && (format == "jpeg" || format == "png") {
			art, kind = data, format
			next.Art = p.Art.ID
		} else if edit && old.Digest == fmt.Sprintf("%x", sha256.Sum256([]byte(p.Text))) {
			return old, errors.New("announcement image unavailable")
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return old, err
	}
	body := bytes.NewBuffer(raw)
	mime := "application/json"
	if len(art) > 0 {
		body = new(bytes.Buffer)
		w := multipart.NewWriter(body)
		if err := w.WriteField("payload_json", string(raw)); err != nil {
			return old, err
		}
		part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {fmt.Sprintf(`form-data; name="files[0]"; filename="openpak-update.%s"`, kind)}, "Content-Type": {"image/" + kind}})
		if err != nil {
			return old, err
		}
		if _, err = part.Write(art); err != nil {
			return old, err
		}
		if err = w.Close(); err != nil {
			return old, err
		}
		mime = w.FormDataContentType()
	}
	if f.service.Killed() {
		return old, ErrKilled
	}
	var receipt struct {
		ID          string                      `json:"id"`
		Channel     string                      `json:"channel_id"`
		Attachments []struct{ Filename string } `json:"attachments"`
	}
	if reserve != nil {
		if err := reserve(); err != nil {
			return old, err
		}
	}
	err = f.request(ctx, method, path, mime, body, &receipt)
	// Only retry a definitively rejected upload as text. Retain the same
	// nonce and leave the attachment pending for the next reconciliation.
	if status, ok := err.(fluxerRejection); ok && len(art) > 0 && !edit {
		switch status {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType:
			if f.service.Killed() {
				return old, ErrKilled
			}
			next.Art = ""
			err = f.request(ctx, method, path, "application/json", bytes.NewReader(raw), &receipt)
		}
	}
	if err != nil {
		return old, err
	}
	if !validSnowflake(receipt.ID) || receipt.Channel != f.channel || edit && receipt.ID != old.Message {
		return old, errors.New("invalid Fluxer receipt")
	}
	next.Message = receipt.ID
	if len(art) > 0 && (len(receipt.Attachments) != 1 || receipt.Attachments[0].Filename != "openpak-update."+kind) {
		// Acknowledge the message ID even if the image needs a later PATCH.
		next.Art = old.Art
	}
	if next.Art == "" && old.Art != "" && len(receipt.Attachments) > 0 {
		return old, errors.New("image removal unconfirmed")
	}
	return next, nil
}

// Require a guild text or announcement channel with an explicit @everyone
// Send Messages denial. The operator controls the separate bot exception.
func (f *Fluxer) checkDestination(ctx context.Context) error {
	var ch struct {
		ID         string `json:"id"`
		Guild      string `json:"guild_id"`
		Type       *int   `json:"type"`
		Overwrites []struct {
			ID    string `json:"id"`
			Type  int    `json:"type"`
			Deny  uint64 `json:"deny,string"`
			Allow uint64 `json:"allow,string"`
		} `json:"permission_overwrites"`
	}
	if err := f.request(ctx, http.MethodGet, "", "", nil, &ch); err != nil {
		return err
	}
	const sendMessages = 1 << 11
	if (f.guild == "" || ch.Guild == f.guild) && ch.ID == f.channel && validSnowflake(ch.Guild) && ch.Type != nil && (*ch.Type == 0 || *ch.Type == 5) {
		for _, p := range ch.Overwrites {
			if p.Type == 0 && p.ID == ch.Guild && p.Deny&sendMessages != 0 && p.Allow&sendMessages == 0 {
				return nil
			}
		}
	}
	return errors.New("Fluxer updates requires a read-only channel")
}

type fluxerRejection int

func (status fluxerRejection) Error() string {
	return fmt.Sprintf("Fluxer did not confirm request (HTTP %d)", status)
}

func (f *Fluxer) request(ctx context.Context, method, path, mime string, body io.Reader, result any) error {
	return f.requestURL(ctx, method, f.endpoint+path, mime, body, result)
}

func (f *Fluxer) requestURL(ctx context.Context, method, endpoint, mime string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errors.New("invalid Fluxer endpoint")
	}
	req.Header.Set("Authorization", "Bot "+f.token)
	if body != nil {
		req.Header.Set("Content-Type", mime)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return errors.New("Fluxer delivery unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fluxerRejection(resp.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result) != nil {
		return fmt.Errorf("Fluxer did not confirm request (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// Match only the public templates in internal/eshop, never changelog text.
var eshopDigest = regexp.MustCompile("^## ⬆️ OpenPak eShop: [1-9][0-9]* Homebrew Updates$")

func isEshopUpdate(text string) bool {
	title, body, ok := strings.Cut(text, "\n\n")
	if !ok {
		return false
	}
	if eshopDigest.MatchString(title) {
		return strings.HasPrefix(body, "New updates are available now on the OpenPak eShop.")
	}
	first, _, _ := strings.Cut(body, "\n")
	return strings.HasPrefix(title, "## ⬆️ eShop Update: ") && !strings.Contains(title, "\n") &&
		strings.HasPrefix(body, "**") && strings.Contains(first, "** has been updated to **") &&
		strings.Contains(first, "** on the OpenPak eShop.")
}
