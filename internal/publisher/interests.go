// SPDX-License-Identifier: AGPL-3.0-only

package publisher

import (
	"context"
	"errors"
	"slices"
	"strings"

	"pakka/internal/memberroles"
)

// Only the first heading of an already approved public announcement can
// choose an audience. Never search release notes or accept source role IDs.
func announcementInterests(text string) []string {
	first, _, _ := strings.Cut(text, "\n")
	heading, ok := strings.CutPrefix(first, "## [")
	if !ok {
		return nil
	}
	name, title, ok := strings.Cut(heading, "] ")
	if !ok || strings.TrimSpace(title) == "" || strings.HasPrefix(strings.TrimSpace(title), "[") {
		return nil
	}
	switch name {
	case "ACNH":
		name = "Animal Crossing: New Horizons"
	case "Harbor", "Quay", "Marina", "Wharf", "Berth", "Pier", "Azahar", "melonDS":
		return []string{"Community Emulators", name}
	case "Community Emulators", "OpenPak Community", "OpenPak Companion", "OpenVerse":
		return []string{name}
	}
	return memberroles.AnnouncementRoles(name)
}

type subscriptionGuild struct {
	Features []string
	ID       string
	Roles    []struct {
		ID, Name, Permissions       string
		Managed, Hoist, Mentionable bool
	}
	Sections []struct {
		Roles    []struct{ ID string }
		Required []string `json:"required_role_ids"`
		MaxRoles *int     `json:"max_roles"`
	} `json:"self_assignable_role_sections"`
}

func (f *Fluxer) subscriptionIDs(ctx context.Context, names []string) ([]string, error) {
	var guild subscriptionGuild
	if err := f.requestURL(ctx, "GET", f.guildEndpoint, "", nil, &guild); err != nil {
		return nil, err
	}
	invalid := errors.New("invalid Community subscription role")
	if guild.ID != f.guild || !slices.Contains(guild.Features, "SELF_ASSIGNABLE_ROLES_ENABLED") {
		return nil, invalid
	}
	optional := map[string]bool{}
	for _, s := range guild.Sections {
		if s.Required != nil && len(s.Required) == 0 && s.MaxRoles == nil {
			for _, choice := range s.Roles {
				optional[choice.ID] = true
			}
		}
	}
	var ids []string
	used := map[string]bool{}
	for _, name := range names {
		id := ""
		for _, r := range guild.Roles {
			if r.Name != name || (name == "eShop" && r.ID != f.eshopRole) {
				continue
			}
			if id != "" || !validSnowflake(r.ID) || r.ID == f.guild || used[r.ID] || !optional[r.ID] || r.Permissions != "0" || r.Managed || r.Hoist || r.Mentionable {
				return nil, invalid
			}
			id = r.ID
		}
		if id == "" {
			return nil, invalid
		}
		used[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}
