// Package memberroles reconciles public, opt-in Discord roles with verified links.
package memberroles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	d "github.com/bwmarrin/discordgo"
)

const verified = "✅ Verified Player"

var snowflake = regexp.MustCompile("^[1-9][0-9]{16,19}$")

type membership struct {
	ID               string `json:"discord_id"`
	Linked           bool
	Platforms, Games []string
}
type ownership map[string][]string

func snapshot(ctx context.Context, url, key, guild string) (map[string]membership, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(url, "/")+"/internal/discord/memberships", strings.NewReader(fmt.Sprintf(`{"guild_id":%q}`, guild)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var data struct{ Members []membership }
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if res.StatusCode != 200 || err != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &data) != nil || data.Members == nil {
		return nil, errors.New("invalid snapshot")
	}
	members := map[string]membership{}
	for _, m := range data.Members {
		if !snowflake.MatchString(m.ID) || !m.Linked || members[m.ID].Linked || m.Platforms == nil || m.Games == nil {
			return nil, errors.New("invalid membership")
		}
		members[m.ID] = m
	}
	return members, nil
}

func choices(m membership) map[string]bool {
	want := map[string]bool{}
	if !m.Linked {
		return want
	}
	want[verified] = true
	for console, p := range policy {
		if slices.Contains(m.Platforms, console) {
			want[console] = true
		}
		for _, game := range p.Games {
			if slices.Contains(m.Games, game) {
				want[game] = true
			}
		}
	}
	return want
}

// Never remove a pre-existing, manually selected interest role.
func reconcile(member *d.Member, m membership, allowed map[string]string, owned ownership, change func(string, bool) error) error {
	id := member.User.ID
	want := choices(m)
	for name, role := range allowed {
		have := slices.Contains(member.Roles, role)
		managed := slices.Contains(owned[id], role)
		if want[name] && !have {
			if err := change(role, true); err != nil {
				return err
			}
			if !managed {
				owned[id] = append(owned[id], role)
			}
		} else if !want[name] && (managed || name == verified) {
			if have {
				if err := change(role, false); err != nil {
					return err
				}
			}
			owned[id] = slices.DeleteFunc(owned[id], func(s string) bool { return s == role })
			if len(owned[id]) == 0 {
				delete(owned, id)
			}
		}
	}
	return nil
}

func save(path string, o ownership) error {
	data, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".new", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func (l layout) sync(ctx context.Context, s *d.Session, url, key, path string) error {
	linked, err := snapshot(ctx, url, key, l.Guild)
	if err != nil {
		return err
	}
	owned := ownership{}
	raw, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(raw, &owned) != nil || owned == nil {
			return errors.New("invalid state")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = save(path, owned); err != nil {
		return err
	}
	opt := d.WithContext(ctx)
	me, err := s.User("@me", opt)
	if err != nil {
		return err
	}
	bot, err := s.GuildMember(l.Guild, me.ID, opt)
	if err != nil {
		return err
	}
	channels, err := s.GuildChannels(l.Guild, opt)
	if err != nil {
		return err
	}
	roles, err := s.GuildRoles(l.Guild, opt)
	if err != nil {
		return err
	}
	names := []string{verified}
	for name, group := range policy {
		names = append(names, name)
		for _, game := range group.Games {
			names = append(names, game)
		}
	}
	allowed := map[string]string{}
	for k, id := range l.availableRoles(names, channels, roles, bot) {
		allowed[names[k]] = id
	}
	if allowed[verified] == "" {
		return errors.New("verification role unavailable")
	}
	remaining := map[string]bool{}
	for id := range owned {
		remaining[id] = true
	}
	after := ""
	failures := 0
	for {
		page, err := s.GuildMembers(l.Guild, after, 1000, opt)
		if err != nil {
			return err
		}
		for _, member := range page {
			id := member.User.ID
			after = id
			delete(remaining, id)
			if member.User.Bot {
				continue
			}
			if err := reconcile(member, linked[id], allowed, owned, func(role string, add bool) error {
				if add {
					return s.GuildMemberRoleAdd(l.Guild, id, role, opt)
				}
				return s.GuildMemberRoleRemove(l.Guild, id, role, opt)
			}); err != nil {
				failures++
			}
			if linked[id].Linked || len(owned[id]) > 0 {
				if err := save(path, owned); err != nil {
					return err
				}
			}
		}
		if len(page) < 1000 {
			break
		}
	}
	for id := range remaining {
		delete(owned, id)
	}
	if err := save(path, owned); err != nil {
		return err
	}
	if failures > 0 || len(allowed) != len(names) {
		return errors.New("incomplete reconciliation")
	}
	return nil
}

// Run only on the existing gateway owner, with dedicated opt-in credentials.
func Run(ctx context.Context, s *d.Session, guild, dir, url, key, layoutPath string, log *slog.Logger) {
	if key == "" {
		return
	}
	l, err := readLayout(layoutPath, guild)
	if err != nil || l.Guild == "" || !snowflake.MatchString(guild) || dir == "" || url == "" {
		log.Warn("Discord role sync configuration incomplete")
		return
	}
	path := filepath.Join(dir, "member-roles-"+guild+".json")
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		if err := l.sync(ctx, s, url, key, path); err != nil {
			log.Warn("Discord role sync incomplete")
		} else {
			log.Info("Discord role sync complete")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
