package liveevents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"pakka/internal/publisher"
)

const httpTimeout = 10 * time.Second

// HTTPError records a non-2xx HTTP status returned by a downstream service.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("http %d: %s", e.Status, e.Message)
}

func newHTTPClient() *http.Client { return &http.Client{Timeout: httpTimeout} }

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

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var errBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &errBody)
		msg := strings.TrimSpace(errBody.Error)
		if msg == "" {
			msg = strings.TrimSpace(errBody.Message)
		}
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		if len(msg) > 220 {
			msg = msg[:220] + "..."
		}
		return &HTTPError{Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// decodePayloadMap parses an event JSON object and injects default string/uint fields when missing.
func decodePayloadMap(raw json.RawMessage, idKey, idVal string, numericID bool, titleKey, titleVal string) (map[string]any, string, string, error) {
	m := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, "", "", fmt.Errorf("payload must be a JSON object: %w", err)
		}
	}
	if idKey != "" {
		if trimmedID := strings.TrimSpace(idVal); trimmedID != "" {
			if _, has := m[idKey]; !has {
				if numericID {
					isCommunityCode := isTwelveDigits(trimmedID) || (m["community_code"] != nil && extractID(m["community_code"], "") == trimmedID)
					if !isCommunityCode {
						if n, err := strconv.ParseUint(trimmedID, 10, 32); err == nil && n > 0 {
							m[idKey] = n
						}
					}
				} else {
					m[idKey] = trimmedID
				}
			}
		}
	}
	if titleKey != "" && strings.TrimSpace(titleVal) != "" {
		if s, _ := m[titleKey].(string); strings.TrimSpace(s) == "" {
			m[titleKey] = strings.TrimSpace(titleVal)
		}
	}
	outID := extractID(m[idKey], idVal)
	outTitle := strings.TrimSpace(titleVal)
	if s, _ := m[titleKey].(string); strings.TrimSpace(s) != "" {
		outTitle = strings.TrimSpace(s)
	}
	return m, outID, outTitle, nil
}

func isTwelveDigits(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractID(v any, fallback string) string {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) != "" {
			return strings.TrimSpace(x)
		}
	case float64:
		if x > 0 {
			return strconv.FormatInt(int64(x), 10)
		}
	case int64:
		if x > 0 {
			return strconv.FormatInt(x, 10)
		}
	}
	return strings.TrimSpace(fallback)
}

func assignCurrentAndUpcoming(st *KindStatus, events []EventSummary) {
	st.Events = events
	for i := range events {
		ev := events[i]
		switch ev.Phase {
		case "live", "results":
			if st.Current == nil {
				cp := ev
				st.Current = &cp
			}
		case "scheduled", "preview":
			st.Upcoming = append(st.Upcoming, ev)
		}
	}
	if st.Current == nil && len(events) > 0 && len(st.Upcoming) == 0 {
		cp := events[0]
		st.Current = &cp
	}
}

// --- Splatoon 3 Events Client (Big Run / Eggstra Work / Challenges) ---

// S3Client reads and manages Splatoon 3 live events on openpak/npln.
type S3Client struct {
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewS3Client creates an S3 events client targeting npln.
func NewS3Client(baseURL, adminKey string) *S3Client {
	return &S3Client{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *S3Client) Configured() bool { return c != nil && c.baseURL != "" }
func (c *S3Client) CanPublish() bool { return c != nil && c.baseURL != "" && c.adminKey != "" }

func s3WireKind(kind string) (string, error) {
	switch kind {
	case KindS3BigRun:
		return "big_run", nil
	case KindS3EggstraWork:
		return "eggstra_work", nil
	case KindS3Challenge:
		return "challenge", nil
	default:
		return "", fmt.Errorf("not an S3 event kind: %q", kind)
	}
}

func prepareS3Envelope(plan publisher.EventPlan) (map[string]any, string, string, error) {
	wireKind, err := s3WireKind(plan.Kind)
	if err != nil {
		return nil, "", "", err
	}
	var outer map[string]any
	if err := json.Unmarshal(plan.Payload, &outer); err != nil {
		return nil, "", "", fmt.Errorf("s3 payload must be a JSON object: %w", err)
	}
	if _, hasNested := outer[wireKind]; hasNested {
		sub, ok := outer[wireKind].(map[string]any)
		if !ok {
			return nil, "", "", fmt.Errorf("s3 envelope %q field must be an object", wireKind)
		}
		if s, _ := sub["id"].(string); strings.TrimSpace(s) == "" && strings.TrimSpace(plan.ID) != "" {
			sub["id"] = strings.TrimSpace(plan.ID)
		}
		if s, _ := sub["title"].(string); strings.TrimSpace(s) == "" && strings.TrimSpace(plan.Title) != "" {
			sub["title"] = strings.TrimSpace(plan.Title)
		}
		outer["kind"] = wireKind
		outer[wireKind] = sub
		return outer, extractID(sub["id"], plan.ID), stringOr(sub["title"], plan.Title), nil
	}
	inner, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, false, "title", plan.Title)
	if err != nil {
		return nil, "", "", err
	}
	return map[string]any{"kind": wireKind, wireKind: inner}, id, title, nil
}

func stringOr(v any, fallback string) string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fallback)
}

type s3EventItem struct {
	Rule         *int            `json:"rule"`
	Stages       []int           `json:"stages"`
	Slots        []ChallengeSlot `json:"slots"`
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Phase        string          `json:"phase"`
	Start        time.Time       `json:"start"`
	End          time.Time       `json:"end"`
	ShiftID      string          `json:"shift_id"`
	Participants int64           `json:"participants"`
	TopScore     int64           `json:"top_score"`
}

func (c *S3Client) Status(ctx context.Context) (map[string]KindStatus, error) {
	var body struct {
		BigRuns      []s3EventItem `json:"big_runs"`
		EggstraWorks []s3EventItem `json:"eggstra_works"`
		Challenges   []s3EventItem `json:"challenges"`
	}
	err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/api/v1/events.json", "", nil, &body)
	res := map[string]KindStatus{}
	toSummaries := func(kind string, items []s3EventItem) []EventSummary {
		out := make([]EventSummary, 0, len(items))
		for _, it := range items {
			st, en := it.Start, it.End
			extra := map[string]string{}
			if it.ShiftID != "" {
				extra["shift_id"] = it.ShiftID
			}
			if len(extra) == 0 {
				extra = nil
			}
			out = append(out, EventSummary{
				Kind:            kind,
				Slots:           it.Slots,
				ChallengeRule:   it.Rule,
				ChallengeStages: it.Stages,
				ID:              it.ID,
				Title:           it.Title,
				Phase:           it.Phase,
				Start:           &st,
				End:             &en,
				Participants:    it.Participants,
				TopScore:        it.TopScore,
				Extra:           extra,
			})
		}
		return out
	}
	groups := map[string][]s3EventItem{
		KindS3BigRun:      body.BigRuns,
		KindS3EggstraWork: body.EggstraWorks,
		KindS3Challenge:   body.Challenges,
	}
	for kind, items := range groups {
		meta, _ := MetaFor(kind)
		ks := KindStatus{
			Kind:       kind,
			Label:      meta.Label,
			Category:   meta.Category,
			Configured: c.Configured(),
			Reachable:  err == nil,
			CanPublish: c.CanPublish(),
		}
		if err != nil {
			ks.Error = err.Error()
		} else {
			assignCurrentAndUpcoming(&ks, toSummaries(kind, items))
		}
		res[kind] = ks
	}
	return res, err
}

func (c *S3Client) DryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, fmt.Errorf("s3 admin key is not configured")
	}
	env, id, title, err := prepareS3Envelope(plan)
	if err != nil {
		return DryRunResult{}, err
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/events/validate", c.adminKey, env, &resp); err != nil {
		return DryRunResult{}, err
	}
	return DryRunResult{
		OK:      true,
		Kind:    plan.Kind,
		ID:      id,
		Title:   title,
		Summary: fmt.Sprintf("validated %s %q against Splatoon 3 npln", plan.Kind, id),
		Detail:  resp,
	}, nil
}

func (c *S3Client) Publish(ctx context.Context, plan publisher.EventPlan) (string, string, error) {
	if !c.CanPublish() {
		return "", "", fmt.Errorf("s3 admin key is not configured")
	}
	env, id, title, err := prepareS3Envelope(plan)
	if err != nil {
		return "", "", err
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPut, c.baseURL+"/internal/v1/events", c.adminKey, env, &resp); err != nil {
		return "", "", err
	}
	return id, title, nil
}

func (c *S3Client) Delete(ctx context.Context, kind, id string) error {
	if !c.CanPublish() {
		return fmt.Errorf("s3 admin key is not configured")
	}
	wireKind, err := s3WireKind(kind)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/internal/v1/events/%s/%s", c.baseURL, wireKind, url.PathEscape(id))
	return doJSON(ctx, c.hc, http.MethodDelete, endpoint, c.adminKey, nil, nil)
}

func (c *S3Client) Participants(ctx context.Context, kind, id string) ([]RewardParticipant, int, error) {
	if !c.CanPublish() {
		return nil, 0, fmt.Errorf("s3 admin key is not configured")
	}
	wireKind, err := s3WireKind(kind)
	if err != nil {
		return nil, 0, err
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Unlinked     int    `json:"unlinked"`
		Participants []struct {
			Subject   string `json:"subject"`
			Matches   int64  `json:"matches"`
			BestScore int64  `json:"best_score"`
		} `json:"participants"`
	}
	endpoint := fmt.Sprintf("%s/internal/v1/events/%s/%s/participants", c.baseURL, wireKind, url.PathEscape(id))
	if err := doJSON(ctx, c.hc, http.MethodGet, endpoint, c.adminKey, nil, &body); err != nil {
		return nil, 0, err
	}
	ns := body.Namespace
	if ns == "" {
		ns = "switch"
	}
	out := make([]RewardParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		out = append(out, RewardParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			Matches:   int(p.Matches),
			Score:     p.BestScore,
		})
	}
	return out, body.Unlinked, nil
}

// --- Mario Kart Official Cup Client (MK8 Wii U & MK8 Deluxe Switch) ---

// MKClient reads and manages official Weekend Cups for either MK8 or MK8D.
type MKClient struct {
	kind     string
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewMKClient creates an official cup client for KindMK8Cup or KindMK8DCup.
func NewMKClient(kind, baseURL, adminKey string) *MKClient {
	return &MKClient{
		kind:     kind,
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *MKClient) Configured() bool { return c != nil && c.baseURL != "" }
func (c *MKClient) CanPublish() bool { return c != nil && c.baseURL != "" && c.adminKey != "" }

type mkTournament struct {
	ID           uint32     `json:"id"`
	Name         string     `json:"name"`
	Code         string     `json:"community_code"`
	RedTeam      string     `json:"red_team"`
	BlueTeam     string     `json:"blue_team"`
	TeamScores   []int64    `json:"team_scores"`
	Start        *time.Time `json:"start"`
	End          *time.Time `json:"end"`
	Participants int64      `json:"participants"`
	Season       int64      `json:"season"`
}

func mkPhase(t mkTournament, now time.Time) string {
	if t.Start == nil || t.End == nil {
		return "live"
	}
	switch {
	case now.Before(*t.Start):
		return "scheduled"
	case now.Before(*t.End):
		return "live"
	default:
		return "ended"
	}
}

func mkWinnerTeam(t mkTournament) string {
	if len(t.TeamScores) < 2 || t.TeamScores[0] == t.TeamScores[1] {
		return ""
	}
	if t.TeamScores[0] > t.TeamScores[1] {
		return "red"
	}
	return "blue"
}

func mkLeader(t mkTournament) string {
	if len(t.TeamScores) < 2 || t.TeamScores[0] == t.TeamScores[1] {
		return ""
	}
	if t.TeamScores[0] > t.TeamScores[1] {
		if t.RedTeam != "" {
			return t.RedTeam
		}
		return "Red"
	}
	if t.BlueTeam != "" {
		return t.BlueTeam
	}
	return "Blue"
}

func (c *MKClient) Status(ctx context.Context, now time.Time) (KindStatus, error) {
	meta, _ := MetaFor(c.kind)
	ks := KindStatus{
		Kind:       c.kind,
		Label:      meta.Label,
		Category:   meta.Category,
		Configured: c.Configured(),
		CanPublish: c.CanPublish(),
	}
	if !c.Configured() {
		return ks, nil
	}
	var page struct {
		Items []mkTournament `json:"items"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/api/v1/tournaments?official=true&limit=20", "", nil, &page); err != nil {
		ks.Error = err.Error()
		return ks, err
	}
	ks.Reachable = true
	events := make([]EventSummary, 0, len(page.Items))
	for _, t := range page.Items {
		extra := map[string]string{}
		if t.Code != "" {
			extra["community_code"] = t.Code
		}
		if t.Season > 0 {
			extra["season"] = strconv.FormatInt(t.Season, 10)
		}
		if t.RedTeam != "" {
			extra["red_team"] = t.RedTeam
		}
		if t.BlueTeam != "" {
			extra["blue_team"] = t.BlueTeam
		}
		if len(t.TeamScores) >= 2 && (t.TeamScores[0] > 0 || t.TeamScores[1] > 0) {
			red, blue := t.RedTeam, t.BlueTeam
			if red == "" {
				red = "Red"
			}
			if blue == "" {
				blue = "Blue"
			}
			if w := mkWinnerTeam(t); w != "" {
				extra["winner_team"] = w
			}
			extra["score"] = fmt.Sprintf("%s %d - %d %s", red, t.TeamScores[0], t.TeamScores[1], blue)
		}
		events = append(events, EventSummary{
			Kind:         c.kind,
			ID:           strconv.FormatUint(uint64(t.ID), 10),
			Title:        t.Name,
			Phase:        mkPhase(t, now),
			Start:        t.Start,
			End:          t.End,
			Participants: t.Participants,
			Leader:       mkLeader(t),
			Extra:        extra,
		})
	}
	assignCurrentAndUpcoming(&ks, events)
	return ks, nil
}

// Tournament fetches a single tournament's metadata and team scores for the given season
// (or the active season when season <= 0).
func (c *MKClient) Tournament(ctx context.Context, id string, season int) (mkTournament, error) {
	if !c.Configured() {
		return mkTournament{}, fmt.Errorf("%s client is not configured", c.kind)
	}
	endpoint := c.baseURL + "/api/v1/tournaments/" + url.PathEscape(id)
	if season > 0 {
		endpoint += "?season=" + strconv.Itoa(season)
	}
	var t mkTournament
	if err := doJSON(ctx, c.hc, http.MethodGet, endpoint, "", nil, &t); err != nil {
		return mkTournament{}, err
	}
	return t, nil
}

func (c *MKClient) DryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, fmt.Errorf("%s admin key is not configured", c.kind)
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "name", plan.Title)
	if err != nil {
		return DryRunResult{}, err
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/tournaments/validate", c.adminKey, payload, &resp); err != nil {
		return DryRunResult{}, err
	}
	return DryRunResult{
		OK:      true,
		Kind:    c.kind,
		ID:      id,
		Title:   title,
		Summary: fmt.Sprintf("validated %s cup %q", c.kind, title),
		Detail:  resp,
	}, nil
}

func (c *MKClient) Publish(ctx context.Context, plan publisher.EventPlan) (string, string, error) {
	if !c.CanPublish() {
		return "", "", fmt.Errorf("%s admin key is not configured", c.kind)
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "name", plan.Title)
	if err != nil {
		return "", "", err
	}
	var resp struct {
		Tournament struct {
			ID   uint32 `json:"id"`
			Name string `json:"name"`
		} `json:"tournament"`
	}
	if err := doJSON(ctx, c.hc, http.MethodPut, c.baseURL+"/internal/v1/tournaments", c.adminKey, payload, &resp); err != nil {
		return "", "", err
	}
	if resp.Tournament.ID > 0 {
		id = strconv.FormatUint(uint64(resp.Tournament.ID), 10)
	}
	if strings.TrimSpace(resp.Tournament.Name) != "" {
		title = strings.TrimSpace(resp.Tournament.Name)
	}
	return id, title, nil
}

func (c *MKClient) Delete(ctx context.Context, id string) error {
	if !c.CanPublish() {
		return fmt.Errorf("%s admin key is not configured", c.kind)
	}
	return doJSON(ctx, c.hc, http.MethodDelete, c.baseURL+"/internal/v1/tournaments/"+url.PathEscape(id), c.adminKey, nil, nil)
}

func (c *MKClient) Participants(ctx context.Context, id string, season int) ([]RewardParticipant, int, error) {
	if !c.CanPublish() {
		return nil, 0, fmt.Errorf("%s admin key is not configured", c.kind)
	}
	endpoint := c.baseURL + "/internal/v1/tournaments/" + url.PathEscape(id) + "/participants"
	if season > 0 {
		endpoint += "?season=" + strconv.Itoa(season)
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Unlinked     int    `json:"unlinked"`
		Participants []struct {
			Subject string `json:"subject"`
			Score   int64  `json:"score"`
			Team    int    `json:"team"`
		} `json:"participants"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, endpoint, c.adminKey, nil, &body); err != nil {
		return nil, 0, err
	}
	ns := body.Namespace
	if ns == "" {
		if c.kind == KindMK8Cup {
			ns = "wiiu"
		} else {
			ns = "switch"
		}
	}
	out := make([]RewardParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		team := ""
		switch p.Team {
		case 0:
			team = "red"
		case 1:
			team = "blue"
		}
		out = append(out, RewardParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			Team:      team,
			Matches:   1,
			Score:     p.Score,
		})
	}
	return out, body.Unlinked, nil
}

// --- ARMS Party Crash Client ---

// ArmsClient reads and manages ARMS Party Crash events on switch-nex.
type ArmsClient struct {
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewArmsClient creates an ARMS Party Crash client targeting switch-nex.
func NewArmsClient(baseURL, adminKey string) *ArmsClient {
	return &ArmsClient{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *ArmsClient) Configured() bool { return c != nil && c.baseURL != "" }
func (c *ArmsClient) CanPublish() bool { return c != nil && c.baseURL != "" && c.adminKey != "" }

type armsFestItem struct {
	ID           uint32    `json:"id"`
	Title        string    `json:"title"`
	Phase        string    `json:"phase"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	FighterAName string    `json:"fighter_a_name"`
	FighterBName string    `json:"fighter_b_name"`
	Participants int64     `json:"participants"`
	Leader       *int      `json:"leader"`
	SlotTotals   []struct {
		Total int64  `json:"total"`
		Count uint32 `json:"count"`
	} `json:"slot_totals"`
}

func armsLeader(f armsFestItem) string {
	if f.Leader == nil {
		return ""
	}
	if *f.Leader == 0 {
		if f.FighterAName != "" {
			return f.FighterAName
		}
		return "Fighter A"
	}
	if f.FighterBName != "" {
		return f.FighterBName
	}
	return "Fighter B"
}

func (c *ArmsClient) Status(ctx context.Context) (KindStatus, error) {
	meta, _ := MetaFor(KindArmsPartyCrash)
	ks := KindStatus{
		Kind:       KindArmsPartyCrash,
		Label:      meta.Label,
		Category:   meta.Category,
		Configured: c.Configured(),
		CanPublish: c.CanPublish(),
	}
	if !c.Configured() {
		return ks, nil
	}
	var body struct {
		Fests []armsFestItem `json:"fests"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/api/v1/fests.json", "", nil, &body); err != nil {
		ks.Error = err.Error()
		return ks, err
	}
	ks.Reachable = true
	events := make([]EventSummary, 0, len(body.Fests))
	for _, f := range body.Fests {
		st, en := f.Start, f.End
		extra := map[string]string{}
		if len(f.SlotTotals) >= 2 && (f.SlotTotals[0].Total > 0 || f.SlotTotals[1].Total > 0) {
			extra["score"] = fmt.Sprintf("%d - %d", f.SlotTotals[0].Total, f.SlotTotals[1].Total)
		}
		if f.FighterAName != "" {
			extra["fighter_a"] = f.FighterAName
		}
		if f.FighterBName != "" {
			extra["fighter_b"] = f.FighterBName
		}
		if f.Leader != nil {
			if *f.Leader == 0 {
				extra["winner_team"] = "0"
			} else if *f.Leader == 1 {
				extra["winner_team"] = "1"
			}
		}
		if len(extra) == 0 {
			extra = nil
		}
		events = append(events, EventSummary{
			Kind:         KindArmsPartyCrash,
			ID:           strconv.FormatUint(uint64(f.ID), 10),
			Title:        f.Title,
			Phase:        f.Phase,
			Start:        &st,
			End:          &en,
			Participants: f.Participants,
			Leader:       armsLeader(f),
			Extra:        extra,
		})
	}
	assignCurrentAndUpcoming(&ks, events)
	return ks, nil
}

func (c *ArmsClient) DryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, fmt.Errorf("arms admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "title", plan.Title)
	if err != nil {
		return DryRunResult{}, err
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/fests/validate", c.adminKey, payload, &resp); err != nil {
		return DryRunResult{}, err
	}
	return DryRunResult{
		OK:      true,
		Kind:    KindArmsPartyCrash,
		ID:      id,
		Title:   title,
		Summary: fmt.Sprintf("validated ARMS Party Crash #%s (%s)", id, title),
		Detail:  resp,
	}, nil
}

func (c *ArmsClient) Publish(ctx context.Context, plan publisher.EventPlan) (string, string, error) {
	if !c.CanPublish() {
		return "", "", fmt.Errorf("arms admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "title", plan.Title)
	if err != nil {
		return "", "", err
	}
	var resp struct {
		Fest struct {
			ID    uint32 `json:"id"`
			Title string `json:"title"`
		} `json:"fest"`
	}
	if err := doJSON(ctx, c.hc, http.MethodPut, c.baseURL+"/internal/v1/fests", c.adminKey, payload, &resp); err != nil {
		return "", "", err
	}
	if resp.Fest.ID > 0 {
		id = strconv.FormatUint(uint64(resp.Fest.ID), 10)
	}
	if strings.TrimSpace(resp.Fest.Title) != "" {
		title = strings.TrimSpace(resp.Fest.Title)
	}
	return id, title, nil
}

func (c *ArmsClient) Delete(ctx context.Context, id string) error {
	if !c.CanPublish() {
		return fmt.Errorf("arms admin key is not configured")
	}
	return doJSON(ctx, c.hc, http.MethodDelete, c.baseURL+"/internal/v1/fests/"+url.PathEscape(id), c.adminKey, nil, nil)
}

func (c *ArmsClient) Participants(ctx context.Context, id string) ([]RewardParticipant, error) {
	if !c.CanPublish() {
		return nil, fmt.Errorf("arms admin key is not configured")
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Participants []struct {
			Subject     string `json:"subject"`
			Team        uint8  `json:"team"`
			Points      int64  `json:"points"`
			Submissions uint32 `json:"submissions"`
		} `json:"participants"`
	}
	endpoint := c.baseURL + "/internal/v1/fests/" + url.PathEscape(id) + "/participants"
	if err := doJSON(ctx, c.hc, http.MethodGet, endpoint, c.adminKey, nil, &body); err != nil {
		return nil, err
	}
	ns := body.Namespace
	if ns == "" {
		ns = "switch"
	}
	out := make([]RewardParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		team := "0"
		if p.Team == 1 {
			team = "1"
		}
		out = append(out, RewardParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			Team:      team,
			Matches:   int(p.Submissions),
			Score:     p.Points,
		})
	}
	return out, nil
}

// --- Switch BCAT Client (Pokémon SV Tera Raids & Tetris 99 Maximus Cups) ---

// BCATClient manages Switch BCAT event datasets on openpak/news (bcatserve).
type BCATClient struct {
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewBCATClient creates a BCAT client pointing at bcatserve.
func NewBCATClient(baseURL, adminKey string) *BCATClient {
	return &BCATClient{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *BCATClient) Configured() bool { return c != nil && c.baseURL != "" }
func (c *BCATClient) CanPublish() bool { return c != nil && c.baseURL != "" && c.adminKey != "" }

func windowPhase(start, end *time.Time, now time.Time) string {
	switch {
	case start != nil && now.Before(*start):
		return "scheduled"
	case end != nil && !now.Before(*end):
		return "ended"
	default:
		return "live"
	}
}

func (c *BCATClient) SVStatus(ctx context.Context, now time.Time) (KindStatus, error) {
	meta, _ := MetaFor(KindSVTeraRaid)
	ks := KindStatus{
		Kind:       KindSVTeraRaid,
		Label:      meta.Label,
		Category:   meta.Category,
		Configured: c.Configured(),
		CanPublish: c.CanPublish(),
	}
	if !c.CanPublish() {
		if c.Configured() {
			ks.Error = "bcat admin key is not configured"
		}
		return ks, nil
	}
	var body struct {
		Targets []struct {
			Target     string     `json:"target"`
			Active     bool       `json:"active"`
			Title      string     `json:"title"`
			EventID    string     `json:"event_id"`
			Identifier uint32     `json:"identifier"`
			Dir        string     `json:"dir"`
			PackID     string     `json:"pack_id"`
			ValidFrom  *time.Time `json:"valid_from"`
			ValidUntil *time.Time `json:"valid_until"`
		} `json:"targets"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/internal/v1/sv/raid/status", c.adminKey, nil, &body); err != nil {
		ks.Error = err.Error()
		return ks, err
	}
	ks.Reachable = true
	byKey := map[string]*EventSummary{}
	var order []string
	for _, t := range body.Targets {
		if !t.Active {
			continue
		}
		id := strings.TrimSpace(t.EventID)
		if id == "" && t.Identifier > 0 {
			id = strconv.FormatUint(uint64(t.Identifier), 10)
		}
		if id == "" {
			id = t.Dir
		}
		if cur, ok := byKey[id]; ok {
			cur.Extra["targets"] = cur.Extra["targets"] + "," + t.Target
			continue
		}
		title := strings.TrimSpace(t.Title)
		if title == "" || title == id || title == t.PackID || title == t.Dir {
			title = "Tera Raid Battle"
		}
		extra := map[string]string{"targets": t.Target}
		if t.Dir != "" {
			extra["dir"] = t.Dir
		}
		if t.PackID != "" {
			extra["pack_id"] = t.PackID
		}
		if t.Identifier > 0 {
			extra["identifier"] = strconv.FormatUint(uint64(t.Identifier), 10)
		}
		byKey[id] = &EventSummary{
			Kind:  KindSVTeraRaid,
			ID:    id,
			Title: title,
			Phase: windowPhase(t.ValidFrom, t.ValidUntil, now),
			Start: t.ValidFrom,
			End:   t.ValidUntil,
			Extra: extra,
		}
		order = append(order, id)
	}
	events := make([]EventSummary, 0, len(order))
	for _, id := range order {
		events = append(events, *byKey[id])
	}
	assignCurrentAndUpcoming(&ks, events)
	return ks, nil
}

func (c *BCATClient) SVDryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, fmt.Errorf("bcat admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "event_id", plan.ID, false, "", plan.Title)
	if err != nil {
		return DryRunResult{}, err
	}
	if title == "" {
		title = "Tera Raid Battle"
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/sv/raid/publish?dry_run=1", c.adminKey, payload, &resp); err != nil {
		return DryRunResult{}, err
	}
	return DryRunResult{
		OK:      true,
		Kind:    KindSVTeraRaid,
		ID:      id,
		Title:   title,
		Summary: fmt.Sprintf("validated SV Tera Raid %q BCAT FlatBuffers", id),
		Detail:  resp,
	}, nil
}

func (c *BCATClient) SVPublish(ctx context.Context, plan publisher.EventPlan) (string, string, error) {
	if !c.CanPublish() {
		return "", "", fmt.Errorf("bcat admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "event_id", plan.ID, false, "", plan.Title)
	if err != nil {
		return "", "", err
	}
	var resp struct {
		EventID string `json:"event_id"`
		Dir     string `json:"dir"`
	}
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/sv/raid/publish", c.adminKey, payload, &resp); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(resp.EventID) != "" {
		id = strings.TrimSpace(resp.EventID)
	} else if id == "" {
		id = resp.Dir
	}
	if title == "" {
		title = "Tera Raid Battle"
	}
	return id, title, nil
}

func (c *BCATClient) SVDelete(ctx context.Context, id string) error {
	if !c.CanPublish() {
		return fmt.Errorf("bcat admin key is not configured")
	}
	endpoint := c.baseURL + "/internal/v1/sv/raid"
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "scarlet", "violet", "both":
		endpoint += "?target=" + url.QueryEscape(strings.ToLower(strings.TrimSpace(id)))
	}
	return doJSON(ctx, c.hc, http.MethodDelete, endpoint, c.adminKey, nil, nil)
}

func (c *BCATClient) T99Status(ctx context.Context, now time.Time) (KindStatus, error) {
	meta, _ := MetaFor(KindT99MaximusCup)
	ks := KindStatus{
		Kind:       KindT99MaximusCup,
		Label:      meta.Label,
		Category:   meta.Category,
		Configured: c.Configured(),
		CanPublish: c.CanPublish(),
	}
	if !c.CanPublish() {
		if c.Configured() {
			ks.Error = "bcat admin key is not configured"
		}
		return ks, nil
	}
	var body struct {
		Active      bool       `json:"active"`
		HasEventDat bool       `json:"has_event_dat"`
		Title       string     `json:"title"`
		EventCode   string     `json:"event_code"`
		Phase       string     `json:"phase"`
		ValidFrom   *time.Time `json:"valid_from"`
		ValidUntil  *time.Time `json:"valid_until"`
		Cup         *struct {
			ID        uint16 `json:"id"`
			EventCode string `json:"event_code"`
			BeginUnix int64  `json:"begin_unix"`
			EndUnix   int64  `json:"end_unix"`
		} `json:"cup"`
	}
	if err := doJSON(ctx, c.hc, http.MethodGet, c.baseURL+"/internal/v1/t99/cup/status", c.adminKey, nil, &body); err != nil {
		ks.Error = err.Error()
		return ks, err
	}
	ks.Reachable = true
	if body.HasEventDat && body.Cup != nil {
		id := strconv.FormatUint(uint64(body.Cup.ID), 10)
		title := strings.TrimSpace(body.Title)
		if title == "" || title == id || title == body.EventCode {
			title = "Maximus Cup"
		}
		var startPtr, endPtr *time.Time
		if body.Cup.BeginUnix > 0 {
			t := time.Unix(body.Cup.BeginUnix, 0).UTC()
			startPtr = &t
		} else if body.ValidFrom != nil {
			startPtr = body.ValidFrom
		}
		if body.Cup.EndUnix > 0 {
			t := time.Unix(body.Cup.EndUnix, 0).UTC()
			endPtr = &t
		} else if body.ValidUntil != nil {
			endPtr = body.ValidUntil
		}
		phase := body.Phase
		if phase == "" {
			phase = windowPhase(startPtr, endPtr, now)
		}
		var extra map[string]string
		if body.EventCode != "" {
			extra = map[string]string{"event_code": body.EventCode}
		}
		assignCurrentAndUpcoming(&ks, []EventSummary{{
			Kind:  KindT99MaximusCup,
			ID:    id,
			Title: title,
			Phase: phase,
			Start: startPtr,
			End:   endPtr,
			Extra: extra,
		}})
	}
	return ks, nil
}

func (c *BCATClient) T99DryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if !c.CanPublish() {
		return DryRunResult{}, fmt.Errorf("bcat admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "", plan.Title)
	if err != nil {
		return DryRunResult{}, err
	}
	if title == "" {
		title = "Maximus Cup"
	}
	var resp map[string]any
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/t99/cup/publish?dry_run=1", c.adminKey, payload, &resp); err != nil {
		return DryRunResult{}, err
	}
	return DryRunResult{
		OK:      true,
		Kind:    KindT99MaximusCup,
		ID:      id,
		Title:   title,
		Summary: fmt.Sprintf("validated Tetris 99 Maximus Cup #%s event.dat", id),
		Detail:  resp,
	}, nil
}

func (c *BCATClient) T99Publish(ctx context.Context, plan publisher.EventPlan) (string, string, error) {
	if !c.CanPublish() {
		return "", "", fmt.Errorf("bcat admin key is not configured")
	}
	payload, id, title, err := decodePayloadMap(plan.Payload, "id", plan.ID, true, "", plan.Title)
	if err != nil {
		return "", "", err
	}
	var resp struct {
		EventCode string `json:"event_code"`
		Cup       *struct {
			ID uint16 `json:"id"`
		} `json:"cup"`
	}
	if err := doJSON(ctx, c.hc, http.MethodPost, c.baseURL+"/internal/v1/t99/cup/publish", c.adminKey, payload, &resp); err != nil {
		return "", "", err
	}
	if resp.Cup != nil && resp.Cup.ID > 0 {
		id = strconv.FormatUint(uint64(resp.Cup.ID), 10)
	}
	if title == "" {
		title = "Maximus Cup"
	}
	return id, title, nil
}

func (c *BCATClient) T99Delete(ctx context.Context) error {
	if !c.CanPublish() {
		return fmt.Errorf("bcat admin key is not configured")
	}
	return doJSON(ctx, c.hc, http.MethodDelete, c.baseURL+"/internal/v1/t99/cup", c.adminKey, nil, nil)
}

// --- Tetris 99 Participant Tracker Client (switch-nex) ---

// T99Client reads Tetris 99 Maximus Cup participants from switch-nex.
type T99Client struct {
	baseURL     string
	internalKey string
	hc          *http.Client
}

// NewT99Client creates a T99 participant client pointing at openpak-switch-tetris-99.
func NewT99Client(baseURL, internalKey string) *T99Client {
	return &T99Client{
		baseURL:     strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		internalKey: strings.TrimSpace(internalKey),
		hc:          newHTTPClient(),
	}
}

func (c *T99Client) Configured() bool { return c != nil && c.baseURL != "" && c.internalKey != "" }

func (c *T99Client) Participants(ctx context.Context, id string) ([]RewardParticipant, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("tetris 99 internal key is not configured")
	}
	var body struct {
		Namespace    string `json:"namespace"`
		Participants []struct {
			Subject string `json:"subject"`
			Rounds  uint32 `json:"rounds"`
		} `json:"participants"`
	}
	endpoint := c.baseURL + "/internal/v1/events/" + url.PathEscape(id) + "/participants"
	if err := doJSON(ctx, c.hc, http.MethodGet, endpoint, c.internalKey, nil, &body); err != nil {
		return nil, err
	}
	ns := body.Namespace
	if ns == "" {
		ns = "switch"
	}
	out := make([]RewardParticipant, 0, len(body.Participants))
	for _, p := range body.Participants {
		if strings.TrimSpace(p.Subject) == "" {
			continue
		}
		out = append(out, RewardParticipant{
			Namespace: ns,
			Subject:   p.Subject,
			Matches:   int(p.Rounds),
		})
	}
	return out, nil
}
