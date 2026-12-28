package memberroles

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"slices"

	d "github.com/bwmarrin/discordgo"
)

type consolePolicy struct {
	Forum string
	Games map[string]string
}

//go:embed role_channels.json
var policyJSON []byte

var policy map[string]consolePolicy

func init() {
	if err := json.Unmarshal(policyJSON, &policy); err != nil {
		panic(err)
	}
}

// Only reviewed console and game channels can have positive role overrides.
// The private deployment map pins names as well as IDs. It never grants access.
type grantChannel struct {
	Name, Parent, Console, Game string
	Type                        d.ChannelType
}
type layout struct {
	Guild    string
	Channels map[string]grantChannel
}

func readLayout(path, guild string) (layout, error) {
	var l layout
	if path == "" {
		return l, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return l, err
	}
	if err = json.Unmarshal(raw, &l); err != nil {
		return l, err
	}
	if l.Guild != guild || len(l.Channels) == 0 {
		return l, errors.New("invalid or mismatched role layout")
	}
	return l, nil
}
func (l layout) matches(id string, all map[string]*d.Channel) (grantChannel, bool) {
	approved, ok := l.Channels[id]
	ch := all[id]
	return approved, ok && ch != nil && ch.GuildID == l.Guild && ch.Name == approved.Name && ch.Type == approved.Type && ch.ParentID == approved.Parent && !ch.NSFW
}
func (l layout) permits(role string, channel string, all map[string]*d.Channel) bool {
	ch, ok := l.matches(channel, all)
	if !ok {
		return false
	}
	rule, ok := policy[ch.Console]
	if !ok {
		return false
	}
	if ch.Type == d.ChannelTypeGuildCategory {
		return ch.Parent == "" && role == ch.Console && ch.Name == ch.Console && ch.Game == ""
	}
	parent, ok := l.matches(ch.Parent, all)
	if !ok || parent.Type != d.ChannelTypeGuildCategory || parent.Console != ch.Console || parent.Parent != "" || parent.Name != ch.Console || parent.Game != "" {
		return false
	}
	switch ch.Type {
	case d.ChannelTypeGuildForum:
		return role == ch.Console && ch.Game == "" && ch.Name == rule.Forum
	case d.ChannelTypeGuildText:
		return ch.Game != "" && rule.Games[ch.Name] == ch.Game && (role == ch.Console || role == ch.Game)
	}
	return false
}
func (l layout) availableRoles(names []string, channels []*d.Channel, all []*d.Role, bot *d.Member) map[int]string {
	// Even a zero-permission guild role may grant access via a channel override.
	byID := map[string]*d.Channel{}
	for _, ch := range channels {
		byID[ch.ID] = ch
	}
	roleNames := map[string]string{}
	for _, r := range all {
		roleNames[r.ID] = r.Name
	}
	overrides := map[string]bool{}
	for _, ch := range channels {
		for _, o := range ch.PermissionOverwrites {
			if o.Type == d.PermissionOverwriteTypeRole && (o.Allow != d.PermissionViewChannel || o.Deny != 0 || !l.permits(roleNames[o.ID], ch.ID, byID)) {
				overrides[o.ID] = true
			}
		}
	}
	positions := 0
	for _, r := range all {
		if slices.Contains(bot.Roles, r.ID) && r.Position > positions {
			positions = r.Position
		}
	}
	accepted := map[int]string{}
	seen := map[int]bool{}
	for _, r := range all {
		k := slices.Index(names, r.Name)
		if k < 0 {
			continue
		}
		if seen[k] {
			delete(accepted, k)
			continue
		}
		seen[k] = true
		if !overrides[r.ID] && !r.Managed && !r.Mentionable && r.Permissions == 0 && r.Position > 0 && r.Position < positions {
			accepted[k] = r.ID
		}
	}
	return accepted
}

// AnnouncementRoles uses the same reviewed game names as the channel policy.
// Ambiguous titles need an explicit platform before they can be routed.
func AnnouncementRoles(title string) []string {
	var match []string
	for console, group := range policy {
		if console == title {
			return []string{console}
		}
		for _, game := range group.Games {
			if game == title {
				if match != nil {
					return nil
				}
				match = []string{console, game}
			}
		}
	}
	return match
}
