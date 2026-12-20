// SPDX-License-Identifier: AGPL-3.0-only

package discord

import (
	"context"
	"fmt"
	"strings"

	"pakka/internal/helpforum"
)

// SetHelpForum attaches the Community Help forum manager to the bot.
func (b *Bot) SetHelpForum(hf *helpforum.Service) {
	b.helpForum = hf
}

// HelpForum returns the attached Community Help forum manager, if any.
func (b *Bot) HelpForum() *helpforum.Service {
	if b == nil {
		return nil
	}
	return b.helpForum
}

// cmdHelpForum handles `!pakka help-forum status|sync|add ...` (staff only).
func (b *Bot) cmdHelpForum(ctx context.Context, in Incoming, args []string) string {
	if !b.isStaff(in) {
		return "help-forum controls are for staff only"
	}
	if b.helpForum == nil {
		return "Community Help forum manager is not initialized."
	}
	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "status":
		st := b.helpForum.Stats()
		last := "never"
		if !st.LastSync.IsZero() {
			last = st.LastSync.UTC().Format("2006-01-02 15:04 UTC")
		}
		chans := "none"
		if len(st.SyncedChannels) > 0 {
			chans = strings.Join(st.SyncedChannels, ", ")
		}
		return fmt.Sprintf(
			"**Community Help Forum**\n"+
				"Backend sync: `%v` · Auto-add reported issues: `%v`\n"+
				"Catalog problems: `%d` · Dynamic reported entries: `%d` · Synced posts: `%d`\n"+
				"Zero-token Discord redirects: `%d` · Published dynamic topics: `%d`\n"+
				"Active channels (%d): `%s`\n"+
				"Last sync: `%s`",
			st.BackendEnabled, st.AutoAdd,
			st.CatalogCount, st.DynamicCount, st.SyncedPosts,
			st.FastPathHits, st.PublishedCount,
			len(st.SyncedChannels), chans,
			last,
		)
	case "sync":
		rep, err := b.helpForum.Sync(ctx)
		if err != nil {
			return "help-forum sync failed: " + err.Error()
		}
		return fmt.Sprintf(
			"Synced Community Help forum across `%d` channels: `%d` created, `%d` updated, `%d` unchanged, `%d` dynamic indexed (`%d` errors).",
			rep.Channels, rep.Created, rep.Updated, rep.Unchanged, rep.Dynamic, rep.Errors,
		)
	case "add":
		// Syntax: !pakka help-forum add <tag> <slug> | <title> | <body>
		if len(args) < 3 {
			return fmt.Sprintf("Usage: `%s help-forum add <Setup|Switch|WiiU|Emulator|Account|Other> <slug> | <title> | <body>`", b.prefix)
		}
		tag := args[1]
		rest := strings.Join(args[2:], " ")
		parts := strings.SplitN(rest, "|", 3)
		if len(parts) < 3 {
			return fmt.Sprintf("Separate slug, title, and body with `|`: `%s help-forum add Switch my-slug | Problem title | Plain-language fix steps`", b.prefix)
		}
		slug := strings.TrimSpace(parts[0])
		title := strings.TrimSpace(parts[1])
		body := strings.TrimSpace(parts[2])
		pub, err := b.helpForum.PublishReportedProblem(ctx, helpforum.ReportedProblem{
			Slug:  slug,
			Tag:   tag,
			Title: title,
			Body:  body,
		}, "en", b.model)
		if err != nil {
			return "help-forum add failed: " + err.Error()
		}
		if pub.Skipped {
			return fmt.Sprintf("Already covered by existing Help forum entry `%s` (%s).", pub.Key, pub.ChannelLink)
		}
		return fmt.Sprintf("Published `%s` to Community Help forum across `%d` language channels (`%d` created, `%d` updated) — `%s`.",
			pub.Key, pub.Created+pub.Updated, pub.Created, pub.Updated, pub.ChannelLink)
	default:
		return fmt.Sprintf("Usage: `%s help-forum status|sync|add <tag> <slug> | <title> | <body>`", b.prefix)
	}
}
