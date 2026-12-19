package splatfest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"pakka/internal/publisher"
)

const maxHTTPBody = 4 << 20

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not allowed")
		},
	}
}

func doJSON(ctx context.Context, hc *http.Client, method, endpoint, internalKey string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	if internalKey != "" {
		req.Header.Set("X-Internal-Key", internalKey)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &e) == nil {
			if e.Error != "" {
				msg = e.Error
			} else if e.Message != "" {
				msg = e.Message
			}
		}
		if len(msg) > 250 {
			msg = msg[:250]
		}
		if msg == "" {
			msg = fmt.Sprintf("http %d", resp.StatusCode)
		}
		return fmt.Errorf("status %d: %s", resp.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ---- Splatoon 1 (OpenSplat + Judd + Rotationator API) ----

// S1Client talks to OpenSplat, Judd, and Rotationator's internal HTTP API.
type S1Client struct {
	openSplatURL string
	juddURL      string
	juddKey      string
	publishURL   string
	publishKey   string
	hc           *http.Client
}

// NewS1Client configures a Splatoon 1 client; empty URLs disable those parts.
func NewS1Client(openSplatURL, juddURL, publishURL, publishKey string) *S1Client {
	return &S1Client{
		openSplatURL: strings.TrimRight(strings.TrimSpace(openSplatURL), "/"),
		juddURL:      strings.TrimRight(strings.TrimSpace(juddURL), "/"),
		publishURL:   strings.TrimRight(strings.TrimSpace(publishURL), "/"),
		publishKey:   strings.TrimSpace(publishKey),
		hc:           newHTTPClient(),
	}
}

func (c *S1Client) Configured() bool {
	return c != nil && (c.openSplatURL != "" || c.juddURL != "" || c.publishURL != "")
}

func (c *S1Client) CanPublish() bool {
	return c != nil && c.publishURL != "" && c.publishKey != ""
}

// WithJuddKey sets the Bearer token used to read GET /api/splatfests/:id/participants on Judd.
func (c *S1Client) WithJuddKey(key string) *S1Client {
	if c != nil {
		c.juddKey = strings.TrimSpace(key)
	}
	return c
}

// CanReadParticipants reports whether Judd participant export is configured.
func (c *S1Client) CanReadParticipants() bool {
	return c != nil && c.juddURL != "" && c.juddKey != ""
}

// Participants reads deduplicated Splatfest participants from Judd.
func (c *S1Client) Participants(ctx context.Context, festID string) ([]SplatfestParticipant, int, error) {
	if !c.CanReadParticipants() {
		return nil, 0, fmt.Errorf("%w: splatoon 1 participant export requires PAKKA_SPLATFEST_S1_JUDD_URL and PAKKA_SPLATFEST_S1_JUDD_KEY", publisher.ErrNotConfigured)
	}
	id, err := strconv.Atoi(strings.TrimSpace(festID))
	if err != nil || id < 0 {
		return nil, 0, fmt.Errorf("%w: s1 fest id must be a non-negative integer", publisher.ErrBadAction)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/splatfests/%d/participants", c.juddURL, id), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.juddKey)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, fmt.Errorf("judd participants HTTP %d", resp.StatusCode)
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Participants []struct {
			PID     string `json:"pid"`
			Team    int    `json:"team"`
			Matches int64  `json:"matches"`
			Wins    int64  `json:"wins"`
		} `json:"participants"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, 0, fmt.Errorf("decode judd participants: %w", err)
	}
	ns := body.Namespace
	if ns == "" {
		ns = "wiiu"
	}
	out := make([]SplatfestParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.PID) == "" {
			continue
		}
		out = append(out, SplatfestParticipant{
			Namespace: ns,
			Subject:   p.PID,
			Team:      strconv.Itoa(p.Team),
			Matches:   p.Matches,
			Wins:      p.Wins,
		})
	}
	return out, 0, nil
}

type openSplatView struct {
	Fests []struct {
		FestID  int `json:"festId"`
		Matches int `json:"matches"`
		Players int `json:"players"`
	} `json:"fests"`
	Selected *int `json:"selected"`
	Judd     *struct {
		FestID  int `json:"festId"`
		Matches int `json:"matches"`
		Players int `json:"players"`
		Teams   []struct {
			Team       int     `json:"team"`
			Players    int     `json:"players"`
			Matches    int     `json:"matches"`
			Wins       int     `json:"wins"`
			WinPercent float64 `json:"winPercent"`
		} `json:"teams"`
		Leader *int `json:"leader"`
	} `json:"judd"`
	Nex *struct {
		FestID  int    `json:"festId"`
		Votes   [2]int `json:"votes"`
		Wins    [2]int `json:"wins"`
		Players int    `json:"players"`
	} `json:"nex"`
	Schedule *struct {
		ID     int      `json:"id"`
		Start  string   `json:"start"`
		End    string   `json:"end"`
		Result string   `json:"result"`
		Stages []int    `json:"stages"`
		Teams  []string `json:"teams"`
	} `json:"schedule"`
	ScheduleAvailable bool `json:"scheduleAvailable"`
	JuddAvailable     bool `json:"juddAvailable"`
}

type rotationatorCurrentResp struct {
	Current *struct {
		ID       int      `json:"id"`
		Teams    []string `json:"teams"`
		Stages   []int    `json:"stages"`
		Announce string   `json:"announce"`
		Start    string   `json:"start"`
		End      string   `json:"end"`
		Result   string   `json:"result"`
	} `json:"current"`
}

type juddFestListEntry struct {
	FestID  int `json:"festId"`
	Matches int `json:"matches"`
	Players int `json:"players"`
}

type juddFestDetail struct {
	FestID  int `json:"festId"`
	Matches int `json:"matches"`
	Players int `json:"players"`
	Teams   []struct {
		Team       int     `json:"team"`
		Players    int     `json:"players"`
		Matches    int     `json:"matches"`
		Wins       int     `json:"wins"`
		WinPercent float64 `json:"winPercent"`
	} `json:"teams"`
	Leader *int `json:"leader"`
}

func parseTimePtr(s string) *time.Time {
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u
	}
	return nil
}

func s1Phase(now time.Time, announce, start, end, result *time.Time) string {
	switch {
	case announce != nil && now.Before(*announce):
		return "scheduled"
	case start != nil && now.Before(*start):
		return "announced"
	case end != nil && now.Before(*end):
		return "live"
	case result != nil && now.Before(*result):
		return "final"
	case result != nil:
		return "closed"
	default:
		return "recorded"
	}
}

// FetchStatus returns the current S1 snapshot from OpenSplat (with Judd fallback) plus
// any upcoming event stored by Rotationator before Announce.
func (c *S1Client) FetchStatus(ctx context.Context, now time.Time) GameSnapshot {
	snap := GameSnapshot{
		Game:                "s1",
		Label:               "Splatoon (Wii U)",
		Configured:          c.Configured(),
		CanPublish:          c.CanPublish(),
		CanReadParticipants: c.CanReadParticipants(),
		Fests:               []FestStatus{},
	}
	if !snap.Configured {
		return snap
	}
	if !snap.CanPublish {
		snap.PublishNote = "Set PAKKA_SPLATFEST_S1_PUBLISH_URL and PAKKA_SPLATFEST_S1_PUBLISH_KEY to enable Wii U Splatfest publishing."
	}

	var curScheduled *rotationatorCurrentResp
	if c.CanPublish() {
		var rc rotationatorCurrentResp
		if err := doJSON(ctx, c.hc, http.MethodGet, c.publishURL+"/internal/v1/festival/current", c.publishKey, nil, &rc); err == nil {
			curScheduled = &rc
		}
	}

	var errs []string
	var active *FestStatus
	byID := map[string]*FestStatus{}

	if c.openSplatURL != "" {
		var view openSplatView
		if err := doJSON(ctx, c.hc, http.MethodGet, c.openSplatURL+"/api/splatfest", "", nil, &view); err != nil {
			errs = append(errs, "opensplat: "+err.Error())
		} else {
			snap.Reachable = true
			for _, f := range view.Fests {
				id := strconv.Itoa(f.FestID)
				fs := &FestStatus{
					Game:              "s1",
					ID:                id,
					Title:             "Splatfest #" + id,
					Phase:             "recorded",
					TotalMatches:      f.Matches,
					TotalParticipants: f.Players,
				}
				byID[id] = fs
			}
			// Ensure selected tally matches the scheduled fest if one exists.
			if view.Schedule != nil && (view.Selected == nil || *view.Selected != view.Schedule.ID) {
				var sel openSplatView
				if err := doJSON(ctx, c.hc, http.MethodGet, fmt.Sprintf("%s/api/splatfest?id=%d", c.openSplatURL, view.Schedule.ID), "", nil, &sel); err == nil {
					view.Judd = sel.Judd
					view.Nex = sel.Nex
					view.Selected = sel.Selected
				}
			}
			if view.Schedule != nil {
				id := strconv.Itoa(view.Schedule.ID)
				fs := byID[id]
				if fs == nil {
					fs = &FestStatus{Game: "s1", ID: id}
					byID[id] = fs
				}
				fs.Start = parseTimePtr(view.Schedule.Start)
				fs.End = parseTimePtr(view.Schedule.End)
				fs.Result = parseTimePtr(view.Schedule.Result)
				fs.Stages = append([]int(nil), view.Schedule.Stages...)
				if len(view.Schedule.Teams) == 2 {
					fs.Title = view.Schedule.Teams[0] + " vs " + view.Schedule.Teams[1]
					fs.Teams = []TeamStatus{
						{Index: 0, ID: "0", Name: view.Schedule.Teams[0]},
						{Index: 1, ID: "1", Name: view.Schedule.Teams[1]},
					}
				} else {
					fs.Title = "Splatfest #" + id
				}
				fs.Phase = s1Phase(now, nil, fs.Start, fs.End, fs.Result)
				active = fs
			}
			applyJudd := func(j *juddFestDetail, fs *FestStatus) {
				if j == nil || fs == nil {
					return
				}
				fs.TotalMatches = j.Matches
				if j.Players > fs.TotalParticipants {
					fs.TotalParticipants = j.Players
				}
				for _, jt := range j.Teams {
					for len(fs.Teams) <= jt.Team && jt.Team < 2 {
						idx := len(fs.Teams)
						fs.Teams = append(fs.Teams, TeamStatus{Index: idx, ID: strconv.Itoa(idx), Name: fmt.Sprintf("Team %d", idx+1)})
					}
					if jt.Team >= 0 && jt.Team < len(fs.Teams) {
						fs.Teams[jt.Team].Participants = jt.Players
						fs.Teams[jt.Team].Matches = jt.Matches
						fs.Teams[jt.Team].Wins = jt.Wins
						fs.Teams[jt.Team].WinPercent = jt.WinPercent
					}
				}
				if j.Leader != nil && *j.Leader >= 0 && *j.Leader < len(fs.Teams) {
					idx := *j.Leader
					fs.LeaderIndex = &idx
					fs.LeaderName = fs.Teams[idx].Name
				}
			}
			if view.Judd != nil {
				id := strconv.Itoa(view.Judd.FestID)
				fs := byID[id]
				if fs == nil {
					fs = &FestStatus{Game: "s1", ID: id, Title: "Splatfest #" + id, Phase: "recorded"}
					byID[id] = fs
				}
				j := juddFestDetail(*view.Judd)
				applyJudd(&j, fs)
				if active == nil {
					active = fs
				}
			}
		}
	}

	// Judd fallback if OpenSplat was unset or failed.
	if !snap.Reachable && c.juddURL != "" {
		var list []juddFestListEntry
		if err := doJSON(ctx, c.hc, http.MethodGet, c.juddURL+"/api/splatfests", "", nil, &list); err != nil {
			errs = append(errs, "judd: "+err.Error())
		} else {
			snap.Reachable = true
			for _, f := range list {
				id := strconv.Itoa(f.FestID)
				fs := &FestStatus{
					Game:              "s1",
					ID:                id,
					Title:             "Splatfest #" + id,
					Phase:             "recorded",
					TotalMatches:      f.Matches,
					TotalParticipants: f.Players,
				}
				byID[id] = fs
			}
			if len(list) > 0 {
				var detail juddFestDetail
				if err := doJSON(ctx, c.hc, http.MethodGet, fmt.Sprintf("%s/api/splatfests/%d", c.juddURL, list[0].FestID), "", nil, &detail); err == nil {
					id := strconv.Itoa(detail.FestID)
					fs := byID[id]
					fs.TotalMatches = detail.Matches
					fs.TotalParticipants = detail.Players
					for _, jt := range detail.Teams {
						fs.Teams = append(fs.Teams, TeamStatus{
							Index: jt.Team, ID: strconv.Itoa(jt.Team), Name: fmt.Sprintf("Team %d", jt.Team+1),
							Participants: jt.Players, Matches: jt.Matches, Wins: jt.Wins, WinPercent: jt.WinPercent,
						})
					}
					if detail.Leader != nil && *detail.Leader >= 0 && *detail.Leader < len(fs.Teams) {
						idx := *detail.Leader
						fs.LeaderIndex = &idx
						fs.LeaderName = fs.Teams[idx].Name
					}
					active = fs
				}
			}
		}
	}

	// Merge Rotationator current scheduled metadata (covers pre-Announce window before OpenSplat sees it).
	if curScheduled != nil && curScheduled.Current != nil {
		cur := curScheduled.Current
		id := strconv.Itoa(cur.ID)
		fs := byID[id]
		if fs == nil {
			fs = &FestStatus{Game: "s1", ID: id}
			byID[id] = fs
		}
		if fs.Announce == nil {
			fs.Announce = parseTimePtr(cur.Announce)
		}
		if fs.Start == nil {
			fs.Start = parseTimePtr(cur.Start)
		}
		if fs.End == nil {
			fs.End = parseTimePtr(cur.End)
		}
		if fs.Result == nil {
			fs.Result = parseTimePtr(cur.Result)
		}
		if len(fs.Stages) == 0 {
			fs.Stages = append([]int(nil), cur.Stages...)
		}
		if len(cur.Teams) == 2 && len(fs.Teams) == 0 {
			fs.Title = cur.Teams[0] + " vs " + cur.Teams[1]
			fs.Teams = []TeamStatus{
				{Index: 0, ID: "0", Name: cur.Teams[0]},
				{Index: 1, ID: "1", Name: cur.Teams[1]},
			}
		}
		fs.Phase = s1Phase(now, fs.Announce, fs.Start, fs.End, fs.Result)
		if active == nil && (fs.Phase == "scheduled" || fs.Phase == "announced" || fs.Phase == "live" || fs.Phase == "final") {
			active = fs
		}
	}

	for _, fs := range byID {
		snap.Fests = append(snap.Fests, *fs)
	}
	if active != nil {
		cp := *active
		snap.Current = &cp
	}
	if len(errs) > 0 && !snap.Reachable {
		snap.Error = strings.Join(errs, "; ")
	}
	return snap
}

type s1FestPayload struct {
	ID       int      `json:"id"`
	Teams    []string `json:"teams"`
	Stages   []int    `json:"stages"`
	Announce string   `json:"announce"`
	Start    string   `json:"start"`
	End      string   `json:"end"`
	Result   string   `json:"result"`
}

type s1APIResp struct {
	OK      bool              `json:"ok"`
	DryRun  bool              `json:"dry_run"`
	ID      int               `json:"id"`
	Bytes   int               `json:"bytes"`
	SHA256  string            `json:"sha256"`
	DataIDs map[string]string `json:"data_ids"`
}

func toS1Payload(plan publisher.SplatfestPlan) (s1FestPayload, error) {
	id, err := strconv.Atoi(plan.ID)
	if err != nil {
		return s1FestPayload{}, err
	}
	return s1FestPayload{
		ID:       id,
		Teams:    plan.Teams,
		Stages:   plan.Stages,
		Announce: plan.Announce.UTC().Format(time.RFC3339),
		Start:    plan.Start.UTC().Format(time.RFC3339),
		End:      plan.End.UTC().Format(time.RFC3339),
		Result:   plan.Result.UTC().Format(time.RFC3339),
	}, nil
}

// DryRun validates and builds Festival.byaml via Rotationator without uploading to BOSS.
func (c *S1Client) DryRun(ctx context.Context, plan publisher.SplatfestPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, errors.New("splatoon 1 publish API is not configured")
	}
	payload, err := toS1Payload(plan)
	if err != nil {
		return DryRunResult{}, err
	}
	var resp s1APIResp
	if err := doJSON(ctx, c.hc, http.MethodPost, c.publishURL+"/internal/v1/festival/dry-run", c.publishKey, payload, &resp); err != nil {
		return DryRunResult{}, fmt.Errorf("rotationator dry-run: %w", err)
	}
	return DryRunResult{
		OK:      resp.OK,
		Game:    "s1",
		ID:      plan.ID,
		Message: fmt.Sprintf("generated Festival.byaml (%d bytes, sha256 %s) without uploading", resp.Bytes, shortHex(resp.SHA256)),
		Bytes:   resp.Bytes,
		SHA256:  resp.SHA256,
		Plan:    plan,
	}, nil
}

// Publish generates and uploads Festival.byaml to all three regional optdat2 BOSS apps.
func (c *S1Client) Publish(ctx context.Context, plan publisher.SplatfestPlan) (publisher.Result, error) {
	if !c.CanPublish() {
		return publisher.Result{}, publisher.ErrNotConfigured
	}
	payload, err := toS1Payload(plan)
	if err != nil {
		return publisher.Result{}, err
	}
	var resp s1APIResp
	if err := doJSON(ctx, c.hc, http.MethodPost, c.publishURL+"/internal/v1/festival/publish", c.publishKey, payload, &resp); err != nil {
		return publisher.Result{}, fmt.Errorf("rotationator publish: %w", err)
	}
	var pairs []string
	for k, v := range resp.DataIDs {
		pairs = append(pairs, k+":"+v)
	}
	return publisher.Result{
		Status: "published",
		Refs: map[string]string{
			"game":     "s1",
			"fest":     plan.ID,
			"data_ids": strings.Join(pairs, ","),
		},
	}, nil
}

// ---- Splatoon 2 (switch-nex + bcatserve native BCAT generator) ----

// S2Client reads Splatoon 2 Splatfest tallies from switch-nex and publishes fesdata/ packs via bcatserve.
type S2Client struct {
	baseURL     string
	publishURL  string
	publishKey  string
	internalKey string
	hc          *http.Client
}

// NewS2Client configures a Splatoon 2 reader.
func NewS2Client(baseURL string) *S2Client {
	return &S2Client{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), hc: newHTTPClient()}
}

// WithPublish configures bcatserve's S2 Festival.byaml generator endpoints and admin key.
func (c *S2Client) WithPublish(publishURL, publishKey string) *S2Client {
	if c != nil {
		c.publishURL = strings.TrimRight(strings.TrimSpace(publishURL), "/")
		c.publishKey = strings.TrimSpace(publishKey)
	}
	return c
}

// WithInternalKey configures the X-Internal-Key for reading participants on switch-nex.
func (c *S2Client) WithInternalKey(key string) *S2Client {
	if c != nil {
		c.internalKey = strings.TrimSpace(key)
	}
	return c
}

func (c *S2Client) Configured() bool { return c != nil && (c.baseURL != "" || c.publishURL != "") }
func (c *S2Client) CanPublish() bool { return c != nil && c.publishURL != "" && c.publishKey != "" }
func (c *S2Client) CanReadParticipants() bool {
	return c != nil && c.baseURL != "" && c.internalKey != ""
}

type s2FestsResp struct {
	Game  string `json:"game"`
	Fests []struct {
		ID               uint32    `json:"id"`
		Participants     uint32    `json:"participants"`
		TeamParticipants [3]uint32 `json:"team_participants"`
		TeamScores       [3]uint64 `json:"team_scores"`
		Leader           *int      `json:"leader"`
	} `json:"fests"`
}

type s2CurrentResp struct {
	Festival *struct {
		ID    int `json:"id"`
		Teams []struct {
			Index     int    `json:"index"`
			Name      string `json:"name"`
			ShortName string `json:"short_name"`
		} `json:"teams"`
		SpecialStage int        `json:"special_stage"`
		Announce     *time.Time `json:"announce"`
		Start        *time.Time `json:"start"`
		End          *time.Time `json:"end"`
		Result       *time.Time `json:"result"`
	} `json:"festival"`
}

// FetchStatus reads GET /api/v1/fests.json on switch-nex and optional BCAT schedule metadata from bcatserve.
func (c *S2Client) FetchStatus(ctx context.Context, now time.Time) GameSnapshot {
	snap := GameSnapshot{
		Game:                "s2",
		Label:               "Splatoon 2 (Switch)",
		Configured:          c.Configured(),
		CanPublish:          c.CanPublish(),
		CanReadParticipants: c.CanReadParticipants(),
		Fests:               []FestStatus{},
	}
	if !snap.Configured {
		return snap
	}
	if !snap.CanPublish {
		snap.PublishNote = "Set PAKKA_SPLATFEST_S2_PUBLISH_URL and PAKKA_SPLATFEST_S2_PUBLISH_KEY (matching BCAT_S2_FEST_ADMIN_KEY) to enable Splatoon 2 Splatfest publishing."
	}
	var errs []string
	byID := map[string]*FestStatus{}

	if c.baseURL != "" {
		var resp s2FestsResp
		if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/api/v1/fests.json", "", nil, &resp); err != nil {
			errs = append(errs, "switch-nex: "+err.Error())
		} else {
			snap.Reachable = true
			for _, f := range resp.Fests {
				id := strconv.FormatUint(uint64(f.ID), 10)
				fs := &FestStatus{
					Game:              "s2",
					ID:                id,
					Title:             "Splatfest #" + id,
					Phase:             "recorded",
					TotalParticipants: int(f.Participants),
				}
				for i := 0; i < 3; i++ {
					if i == 2 && f.TeamParticipants[i] == 0 && f.TeamScores[i] == 0 {
						continue
					}
					fs.Teams = append(fs.Teams, TeamStatus{
						Index:        i,
						ID:           strconv.Itoa(i),
						Name:         fmt.Sprintf("Team %d", i+1),
						Participants: int(f.TeamParticipants[i]),
						Score:        f.TeamScores[i],
					})
				}
				if f.Leader != nil && *f.Leader >= 0 && *f.Leader < len(fs.Teams) {
					idx := *f.Leader
					fs.LeaderIndex = &idx
					fs.LeaderName = fs.Teams[idx].Name
				}
				byID[id] = fs
			}
		}
	}

	var curID string
	if c.CanPublish() {
		var cur s2CurrentResp
		if err := doJSON(ctx, c.hc, http.MethodGet, c.publishURL+"/internal/v1/s2/festival/current", c.publishKey, nil, &cur); err != nil {
			errs = append(errs, "bcat: "+err.Error())
		} else {
			snap.Reachable = true
			if cur.Festival != nil && cur.Festival.ID > 0 {
				f := cur.Festival
				curID = strconv.Itoa(f.ID)
				fs := byID[curID]
				if fs == nil {
					fs = &FestStatus{Game: "s2", ID: curID}
					byID[curID] = fs
				}
				if f.Announce != nil {
					u := f.Announce.UTC()
					fs.Announce = &u
				}
				if f.Start != nil {
					u := f.Start.UTC()
					fs.Start = &u
				}
				if f.End != nil {
					u := f.End.UTC()
					fs.End = &u
				}
				if f.Result != nil {
					u := f.Result.UTC()
					fs.Result = &u
				}
				fs.Phase = s1Phase(now, fs.Announce, fs.Start, fs.End, fs.Result)
				var names []string
				for _, t := range f.Teams {
					if t.Index < 0 || t.Index > 1 || strings.TrimSpace(t.Name) == "" {
						continue
					}
					for len(fs.Teams) <= t.Index {
						idx := len(fs.Teams)
						fs.Teams = append(fs.Teams, TeamStatus{Index: idx, ID: strconv.Itoa(idx), Name: fmt.Sprintf("Team %d", idx+1)})
					}
					fs.Teams[t.Index].Name = t.Name
					names = append(names, t.Name)
				}
				if len(names) == 2 {
					fs.Title = names[0] + " vs " + names[1]
				}
				if fs.LeaderIndex != nil && *fs.LeaderIndex >= 0 && *fs.LeaderIndex < len(fs.Teams) {
					fs.LeaderName = fs.Teams[*fs.LeaderIndex].Name
				}
			}
		}
	}

	for _, fs := range byID {
		snap.Fests = append(snap.Fests, *fs)
	}
	if curID != "" && byID[curID] != nil {
		cp := *byID[curID]
		snap.Current = &cp
	} else if len(snap.Fests) > 0 {
		cp := snap.Fests[0]
		snap.Current = &cp
	}
	if len(errs) > 0 && !snap.Reachable {
		snap.Error = strings.Join(errs, "; ")
	}
	return snap
}

type s2FestPayload struct {
	ID           int          `json:"id"`
	Teams        []string     `json:"teams"`
	Colors       [][4]float32 `json:"colors,omitempty"`
	SpecialStage *int         `json:"special_stage,omitempty"`
	Announce     time.Time    `json:"announce"`
	Start        time.Time    `json:"start"`
	End          time.Time    `json:"end"`
	Result       time.Time    `json:"result"`
}

type s2FestResp struct {
	OK     bool   `json:"ok"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func toS2Payload(plan publisher.SplatfestPlan) (s2FestPayload, error) {
	id, err := strconv.Atoi(plan.ID)
	if err != nil {
		return s2FestPayload{}, err
	}
	return s2FestPayload{
		ID:           id,
		Teams:        plan.Teams,
		Colors:       plan.Colors,
		SpecialStage: plan.SpecialStage,
		Announce:     plan.Announce.UTC(),
		Start:        plan.Start.UTC(),
		End:          plan.End.UTC(),
		Result:       plan.Result.UTC(),
	}, nil
}

// DryRun validates and renders fesdata/Festival.byaml on bcatserve without writing to disk.
func (c *S2Client) DryRun(ctx context.Context, plan publisher.SplatfestPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, errors.New("splatoon 2 publish API is not configured")
	}
	payload, err := toS2Payload(plan)
	if err != nil {
		return DryRunResult{}, err
	}
	var resp s2FestResp
	if err := doJSON(ctx, c.hc, http.MethodPost, c.publishURL+"/internal/v1/s2/festival/dry-run", c.publishKey, payload, &resp); err != nil {
		return DryRunResult{}, fmt.Errorf("bcat dry-run: %w", err)
	}
	return DryRunResult{
		OK:      resp.OK,
		Game:    "s2",
		ID:      plan.ID,
		Message: fmt.Sprintf("generated S2 Festival.byaml (%d bytes, sha256 %s) without writing", resp.Bytes, shortHex(resp.SHA256)),
		Bytes:   resp.Bytes,
		SHA256:  resp.SHA256,
		Plan:    plan,
	}, nil
}

// Publish renders fesdata/Festival.byaml, updates BCAT manifest, and reloads bcatserve.
func (c *S2Client) Publish(ctx context.Context, plan publisher.SplatfestPlan) (publisher.Result, error) {
	if !c.CanPublish() {
		return publisher.Result{}, publisher.ErrNotConfigured
	}
	payload, err := toS2Payload(plan)
	if err != nil {
		return publisher.Result{}, err
	}
	var resp s2FestResp
	if err := doJSON(ctx, c.hc, http.MethodPost, c.publishURL+"/internal/v1/s2/festival/publish", c.publishKey, payload, &resp); err != nil {
		return publisher.Result{}, fmt.Errorf("bcat publish: %w", err)
	}
	return publisher.Result{
		Status: "published",
		Refs: map[string]string{
			"game":   "s2",
			"fest":   plan.ID,
			"sha256": shortHex(resp.SHA256),
		},
	}, nil
}

// Participants reads Splatfest voters and match uploaders from switch-nex.
func (c *S2Client) Participants(ctx context.Context, festID string) ([]SplatfestParticipant, int, error) {
	if !c.CanReadParticipants() {
		return nil, 0, fmt.Errorf("%w: splatoon 2 participant export requires PAKKA_SPLATFEST_S2_URL and PAKKA_SPLATFEST_S2_INTERNAL_KEY", publisher.ErrNotConfigured)
	}
	id, err := strconv.ParseUint(strings.TrimSpace(festID), 10, 32)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: s2 fest id must be an unsigned 32-bit integer", publisher.ErrBadAction)
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Participants []struct {
			Subject string `json:"subject"`
			Team    uint8  `json:"team"`
			Matches uint64 `json:"matches"`
			Voted   bool   `json:"voted"`
		} `json:"participants"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, fmt.Sprintf("%s/internal/v1/fests/%d/participants", c.baseURL, id), c.internalKey, nil, &body); err != nil {
		return nil, 0, fmt.Errorf("switch-nex participants: %w", err)
	}
	ns := body.Namespace
	if ns == "" {
		ns = "switch"
	}
	out := make([]SplatfestParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		out = append(out, SplatfestParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			Team:      strconv.Itoa(int(p.Team)),
			Matches:   int64(p.Matches),
			Voted:     p.Voted,
		})
	}
	return out, 0, nil
}

// ---- Splatoon 3 (npln read + internal admin API) ----

// S3Client reads and manages Splatoon 3 Splatfests via npln.
type S3Client struct {
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewS3Client configures a Splatoon 3 client.
func NewS3Client(baseURL, adminKey string) *S3Client {
	return &S3Client{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *S3Client) Configured() bool          { return c != nil && c.baseURL != "" }
func (c *S3Client) CanPublish() bool          { return c != nil && c.baseURL != "" && c.adminKey != "" }
func (c *S3Client) CanReadParticipants() bool { return c.CanPublish() }

type s3FestsResp struct {
	Game  string `json:"game"`
	Fests []struct {
		ID               string               `json:"id"`
		State            string               `json:"state"`
		Regions          []string             `json:"regions"`
		GameData         string               `json:"game_data"`
		GameDataRevision string               `json:"game_data_revision"`
		Teams            []string             `json:"teams"`
		Times            map[string]time.Time `json:"times"`
		Entries          map[string]int       `json:"entries_per_team"`
		Matches          int64                `json:"matches"`
		TeamMatches      map[string]int64     `json:"team_matches"`
		TeamWins         map[string]int64     `json:"team_wins"`
		Leader           string               `json:"leader"`
		HasKeys          bool                 `json:"has_keys"`
	} `json:"fests"`
}

// FetchStatus reads GET /api/v1/fests.json on openpak-splatoon-3.
func (c *S3Client) FetchStatus(ctx context.Context, now time.Time) GameSnapshot {
	snap := GameSnapshot{
		Game:                "s3",
		Label:               "Splatoon 3 (Switch)",
		Configured:          c.Configured(),
		CanPublish:          c.CanPublish(),
		CanReadParticipants: c.CanReadParticipants(),
		Fests:               []FestStatus{},
	}
	if !snap.Configured {
		return snap
	}
	if !snap.CanPublish {
		snap.PublishNote = "Set PAKKA_SPLATFEST_S3_ADMIN_KEY (matching NPLN_FEST_ADMIN_KEY) to schedule or cancel Splatoon 3 Splatfests."
	}
	var resp s3FestsResp
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/api/v1/fests.json", "", nil, &resp); err != nil {
		snap.Error = err.Error()
		return snap
	}
	snap.Reachable = true
	for _, f := range resp.Fests {
		phase := f.State
		var openT, startT, midT, endT, closeT *time.Time
		if t, ok := f.Times["open"]; ok {
			u := t.UTC()
			openT = &u
		}
		if t, ok := f.Times["start"]; ok {
			u := t.UTC()
			startT = &u
		}
		if t, ok := f.Times["mid"]; ok {
			u := t.UTC()
			midT = &u
		}
		if t, ok := f.Times["end"]; ok {
			u := t.UTC()
			endT = &u
		}
		if t, ok := f.Times["close"]; ok {
			u := t.UTC()
			closeT = &u
		}
		if phase == "live" && midT != nil && !now.Before(*midT) {
			phase = "halftime"
		}
		fs := FestStatus{
			Game:              "s3",
			ID:                f.ID,
			Title:             friendlyS3Title(f.Teams),
			Phase:             phase,
			Announce:          openT,
			Start:             startT,
			Mid:               midT,
			End:               endT,
			Close:             closeT,
			Regions:           append([]string(nil), f.Regions...),
			GameData:          f.GameData,
			GameDataRevision:  f.GameDataRevision,
			TotalMatches:      int(f.Matches),
			HasDecryptionKeys: f.HasKeys,
		}
		for i, t := range f.Teams {
			cnt := f.Entries[t]
			m := int(f.TeamMatches[t])
			w := int(f.TeamWins[t])
			wp := 0.0
			if m > 0 {
				wp = float64(w) * 100.0 / float64(m)
			}
			fs.TotalParticipants += cnt
			fs.Teams = append(fs.Teams, TeamStatus{
				Index: i, ID: t, Name: t, Participants: cnt, Matches: m, Wins: w, WinPercent: wp,
			})
			if f.Leader != "" && t == f.Leader {
				idx := i
				fs.LeaderIndex = &idx
				fs.LeaderName = t
			}
		}
		snap.Fests = append(snap.Fests, fs)
		if snap.Current == nil && (phase == "announced" || phase == "live" || phase == "halftime" || phase == "final") {
			cp := fs
			snap.Current = &cp
		}
	}
	if snap.Current == nil && len(snap.Fests) > 0 {
		cp := snap.Fests[0]
		snap.Current = &cp
	}
	return snap
}

type s3FestPayload struct {
	ID               string    `json:"id"`
	Regions          []string  `json:"regions"`
	GameData         string    `json:"game_data"`
	GameDataRevision string    `json:"game_data_revision"`
	Teams            []string  `json:"teams"`
	Open             time.Time `json:"open"`
	Start            time.Time `json:"start"`
	Mid              time.Time `json:"mid"`
	End              time.Time `json:"end"`
	Close            time.Time `json:"close"`
}

func toS3Payload(plan publisher.SplatfestPlan) s3FestPayload {
	return s3FestPayload{
		ID:               plan.ID,
		Regions:          plan.Regions,
		GameData:         plan.GameData,
		GameDataRevision: plan.GameDataRevision,
		Teams:            plan.Teams,
		Open:             plan.Announce.UTC(),
		Start:            plan.Start.UTC(),
		Mid:              plan.Mid.UTC(),
		End:              plan.End.UTC(),
		Close:            plan.Close.UTC(),
	}
}

// DryRun validates an S3 Splatfest definition against npln without persisting it.
func (c *S3Client) DryRun(ctx context.Context, plan publisher.SplatfestPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, errors.New("splatoon 3 admin API is not configured")
	}
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/fests/validate", c.adminKey, toS3Payload(plan), nil); err != nil {
		return DryRunResult{}, fmt.Errorf("npln validate: %w", err)
	}
	return DryRunResult{
		OK:      true,
		Game:    "s3",
		ID:      plan.ID,
		Message: fmt.Sprintf("validated Splatfest %s (%s) with NPLN without saving", plan.ID, strings.Join(plan.Teams, " vs ")),
		Plan:    plan,
	}, nil
}

// Publish persists an S3 Splatfest definition via npln's PUT /internal/v1/fests.
func (c *S3Client) Publish(ctx context.Context, plan publisher.SplatfestPlan) (publisher.Result, error) {
	if !c.CanPublish() {
		return publisher.Result{}, publisher.ErrNotConfigured
	}
	if err := doJSON(ctx, c.hc, http.MethodPut, c.baseURL+"/internal/v1/fests", c.adminKey, toS3Payload(plan), nil); err != nil {
		return publisher.Result{}, fmt.Errorf("npln upsert: %w", err)
	}
	return publisher.Result{
		Status: "published",
		Refs: map[string]string{
			"game": "s3",
			"fest": plan.ID,
		},
	}, nil
}

// Cancel removes an S3 Splatfest definition via npln's DELETE /internal/v1/fests/{id}.
func (c *S3Client) Cancel(ctx context.Context, id string) error {
	if !c.CanPublish() {
		return errors.New("splatoon 3 admin API is not configured")
	}
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		return errors.New("invalid Splatfest ID")
	}
	if err := doJSON(ctx, c.hc, http.MethodDelete, c.baseURL+"/internal/v1/fests/"+url.PathEscape(id), c.adminKey, nil, nil); err != nil {
		return fmt.Errorf("npln delete: %w", err)
	}
	return nil
}

// Participants reads linked Splatoon 3 Splatfest participants and unlinked count from npln.
func (c *S3Client) Participants(ctx context.Context, id string) ([]SplatfestParticipant, int, error) {
	if !c.CanReadParticipants() {
		return nil, 0, fmt.Errorf("%w: splatoon 3 participant export requires PAKKA_SPLATFEST_S3_URL and PAKKA_SPLATFEST_S3_ADMIN_KEY", publisher.ErrNotConfigured)
	}
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		return nil, 0, fmt.Errorf("%w: invalid splatfest id", publisher.ErrBadAction)
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Unlinked     int    `json:"unlinked"`
		Participants []struct {
			Subject string `json:"subject"`
			UID     string `json:"uid"`
			Team    string `json:"team"`
			Matches int64  `json:"matches"`
			Voted   bool   `json:"voted"`
		} `json:"participants"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/internal/v1/fests/"+url.PathEscape(id)+"/participants", c.adminKey, nil, &body); err != nil {
		return nil, 0, fmt.Errorf("npln participants: %w", err)
	}
	ns := body.Namespace
	if ns == "" {
		ns = "switch"
	}
	out := make([]SplatfestParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		out = append(out, SplatfestParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			UID:       p.UID,
			Team:      p.Team,
			Matches:   p.Matches,
			Voted:     p.Voted,
		})
	}
	return out, body.Unlinked, nil
}

func isPlaceholderTeam(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "alpha", "bravo", "charlie", "team_alpha", "team_bravo", "team_charlie", "team 1", "team 2", "team 3", "team1", "team2", "team3", "0", "1", "2":
		return true
	}
	return false
}

func friendlyS3Title(teams []string) string {
	var real []string
	for _, t := range teams {
		if trimmed := strings.TrimSpace(t); !isPlaceholderTeam(trimmed) {
			real = append(real, trimmed)
		}
	}
	if len(real) > 0 {
		return strings.Join(real, " vs ")
	}
	return "Splatoon 3 Splatfest"
}

func shortHex(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
