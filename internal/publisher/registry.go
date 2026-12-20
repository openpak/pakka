package publisher

import (
	"context"
	"encoding/json"
	"fmt"

	"pakka/internal/agy"
)

// ToolSpec describes one registered publisher tool.
type ToolSpec struct {
	Name        string `json:"name"`
	Scope       Scope  `json:"scope"`
	Description string `json:"description"`
	// Mode is "auto when templated, else approval" or "approval".
	Mode string `json:"mode"`
}

// Registry lists the publisher tools and what each needs.
func Registry() []ToolSpec {
	return []ToolSpec{
		{ToolChat, ScopeChatPublish, "Publish a reviewed Pakka update to native Community.", "approval"},
		{ToolPost, ScopeOpenVersePost, "Post as the official Pakka account in an OpenVerse community or announcement, optionally with an image from our own assets and a Discuss link; may also go out as News.", "auto for templated news_mirror/splatfest/live_event/tournament/course; approval for free text"},
		{ToolCommunity, ScopeOpenVerseCommunity, "Create an OpenVerse community.", "approval"},
		{ToolNews, ScopeNewsPublish, "Publish a News article with a unique cover image (image_url) to the Switch News channels that fit.", "approval"},
		{ToolBoss, ScopeBossQueue, "Queue a Wii U/3DS BOSS notification (blocked until BOSS keys are provisioned).", "approval"},
		{ToolSplatfest, ScopeSplatfestPublish, "Publish a scheduled Splatfest to the game's backend (Splatoon 1 BOSS, Splatoon 2 BCAT, or Splatoon 3 NPLN).", "approval"},
		{ToolSplatfestReward, ScopeRewardsGrant, "Grant an OpenPak Rewards event or supporter item to verified Splatfest participants.", "approval"},
		{ToolEventPublish, ScopeEventsPublish, "Publish a scheduled live event to the game's backend (Splatoon 3 NPLN, Mario Kart 8 / 8 Deluxe cups, ARMS Party Crash, or Switch BCAT for Pokémon SV / Tetris 99).", "approval"},
		{ToolEventReward, ScopeRewardsGrant, "Grant an OpenPak Rewards event or supporter item to verified live-event participants.", "approval"},
		{ToolOfficialGift, ScopeEventsPublish, "Deliver a PakkaOfficial weekend gift drop to eligible players via the game backend (e.g. ACNH message_cards postcard or /api/v1/rewards).", "approval"},
	}
}

// ModelTools are the tools the language model may call. They all only
// propose: the model holds the draft scope and nothing else.
func ModelTools() []agy.Tool {
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	strArr := func(d string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": d}
	}
	intArr := func(d string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": d}
	}
	return []agy.Tool{
		{Type: "function", Function: agy.FunctionDef{
			Name:        "propose_post",
			Description: "Draft an OpenVerse post as the official Pakka account. Write in plain, friendly player language without internal protocol/service names, RPC codes, hex title IDs, internal event IDs, or retired emulator names. It is NOT published: a staff member must approve it first.",
			Parameters: obj(map[string]any{
				"community":    str("name of the OpenVerse community, e.g. Announcements"),
				"text":         str("the post text, at most 280 characters"),
				"send_as_news": map[string]any{"type": "boolean", "description": "also propose it as Switch News (requires image_url)"},
				"image_url":    str("https://openpak.org/... JPEG cover image (required when send_as_news is true: game screenshot or custom banner with game name/logo, or fitting OpenPak artwork)"),
				"category":     str("announcement or highlights"),
			}, "community", "text"),
		}},
		{Type: "function", Function: agy.FunctionDef{
			Name:        "propose_community",
			Description: "Propose a new OpenVerse community. Write the name and description in plain, friendly player language without internal protocol/service jargon or hex title IDs. A staff member must approve it.",
			Parameters:  obj(map[string]any{"name": str("community name"), "description": str("one sentence")}, "name", "description"),
		}},
		{Type: "function", Function: agy.FunctionDef{
			Name:        "propose_news",
			Description: "Draft a News article for the Switch News channels with a fitting cover image (game screenshot or custom art with the game name/logo, or tailored OpenPak artwork). Write in plain, friendly player language without internal protocol/service names, RPC codes, hex title IDs, internal event IDs, or retired emulator names. A staff member must approve it.",
			Parameters: obj(map[string]any{
				"title":     str("title, at most 100 characters"),
				"text":      str("one paragraph"),
				"image_url": str("https://openpak.org/... JPEG cover image (16:9 game screenshot or custom art with game name/logo, or fitting OpenPak news art)"),
			}, "title", "text", "image_url"),
		}},
		{Type: "function", Function: agy.FunctionDef{
			Name:        "propose_splatfest",
			Description: "Draft a Splatoon 1 (s1), Splatoon 2 (s2), or Splatoon 3 (s3) Splatfest schedule/pack publish for staff approval. Nothing is published until staff approve it.",
			Parameters: obj(map[string]any{
				"game":               str("s1, s2, or s3"),
				"id":                 str("festival ID (positive integer string for s1/s2, e.g. 2101; string id for s3, e.g. JUEA-00201)"),
				"title":              str("optional human display title"),
				"teams":              strArr("2 team names <=12 chars for s1/s2, or 2-3 team IDs for s3"),
				"stages":             intArr("for s1: 3 distinct stage IDs in 0..15"),
				"regions":            strArr("for s3: optional regions (e.g. us, eu, jp, ap)"),
				"game_data":          str("for s3: FestResourceID"),
				"game_data_revision": str("for s3: FestResourceRevision"),
				"announce":           str("RFC3339 announce/open timestamp"),
				"start":              str("RFC3339 start timestamp"),
				"mid":                str("for s3: RFC3339 halftime timestamp"),
				"end":                str("RFC3339 end timestamp"),
				"result":             str("for s1/s2: RFC3339 result timestamp"),
				"close":              str("for s3: RFC3339 close timestamp"),
			}, "game", "id", "teams", "announce", "start", "end"),
		}},
	}
}

// ExecModelTool runs a model tool call as the model actor and returns the
// JSON result for the model. The model can only queue drafts.
func (s *Service) ExecModelTool(ctx context.Context, name, arguments string) string {
	var args map[string]any
	if arguments != "" {
		if err := json.Unmarshal([]byte(arguments), &args); err != nil {
			return `{"error":"bad arguments"}`
		}
	}
	str := func(k string) string { v, _ := args[k].(string); return v }
	var a Action
	switch name {
	case "propose_post":
		cat := CatAnnounce
		if str("category") == CatHighlights {
			cat = CatHighlights
		}
		send, _ := args["send_as_news"].(bool)
		a = Action{Tool: ToolPost, Category: cat, Body: str("text"), Community: CommunityRef{Name: str("community")}, Discuss: true, SendAsNews: send, ImageURL: str("image_url")}
		if send {
			a.Title = firstLine(a.Body)
		}
	case "propose_community":
		a = Action{Tool: ToolCommunity, Category: CatCommunity, Title: str("name"), Description: str("description")}
	case "propose_news":
		a = Action{Tool: ToolNews, Category: CatNews, Title: str("title"), Body: str("text"), ImageURL: str("image_url")}
	case "propose_splatfest":
		var plan SplatfestPlan
		if err := json.Unmarshal([]byte(arguments), &plan); err != nil {
			return `{"error":"bad splatfest plan"}`
		}
		if err := plan.Validate(); err != nil {
			return fmt.Sprintf(`{"error":%q}`, err.Error())
		}
		a = Action{
			Tool:      ToolSplatfest,
			Category:  CatSplatfest,
			EventID:   "splatfest:publish:" + plan.Game + ":" + plan.ID,
			Splatfest: &plan,
		}
	default:
		return `{"error":"unknown tool"}`
	}
	out, err := s.Submit(ctx, Model(), a, false)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}
	b, _ := json.Marshal(map[string]string{"status": out.Mode, "draft_id": out.DraftID, "note": "waiting for staff approval; nothing was published"})
	return string(b)
}
