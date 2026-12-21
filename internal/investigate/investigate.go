// Package investigate runs bounded model-guided diagnostic loops: the model
// may call allowlisted read-only checks, then must return an evidence-backed
// finding. See docs/plan.md Milestone 2.
package investigate

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"pakka/internal/agy"
	"pakka/internal/config"
	"pakka/internal/diagnostics"
	"pakka/internal/evidence"
	"pakka/internal/ops"
	"pakka/internal/privacy"
)

// Diagnosis is the investigation outcome.
type Diagnosis string

// Known diagnoses.
const (
	DiagnosisLocalFailure Diagnosis = "local-failure"
	DiagnosisOutage       Diagnosis = "service-outage"
	DiagnosisHealthy      Diagnosis = "healthy"
	DiagnosisInsufficient Diagnosis = "insufficient-evidence"
)

func (d Diagnosis) valid() bool {
	switch d {
	case DiagnosisLocalFailure, DiagnosisOutage, DiagnosisHealthy, DiagnosisInsufficient:
		return true
	}
	return false
}

// Finding is the validated investigation result. Evidence lists only check
// IDs that actually ran; RecommendedNext is advisory text, never executed.
type Finding struct {
	Diagnosis       Diagnosis `json:"diagnosis"`
	Summary         string    `json:"summary"`
	Evidence        []string  `json:"evidence"`
	RecommendedNext string    `json:"recommended_next"`
}

// Model answers one loop turn: tool calls and/or a final message.
type Model interface {
	Complete(ctx context.Context, messages []agy.Message, tools []agy.Tool) (agy.Message, error)
}

// ClientModel adapts an agy CLI client to Model.
type ClientModel struct {
	Client *agy.Client
}

func (m ClientModel) Escalated() { m.Client.Escalated() }

func RecordEscalation(model Model) {
	if counter, ok := model.(interface{ Escalated() }); ok {
		counter.Escalated()
	}
}

// Complete implements Model.
func (m ClientModel) Complete(ctx context.Context, messages []agy.Message, tools []agy.Tool) (agy.Message, error) {
	return m.Client.Chat(ctx, messages, tools)
}

const systemPrompt = `You are Pakka, a network diagnostician. Use ONLY the provided tools to gather evidence, then give a final finding as JSON: {"diagnosis":"local-failure|service-outage|healthy|insufficient-evidence","summary":"...","evidence":["check-id",...],"recommended_next":"..."}. Cite only checks you actually ran. If the evidence is inconclusive, return insufficient-evidence. No prose outside tool calls and the final JSON.`

// ToolDef binds a model-callable tool name to a diagnostics check. Tools
// take no arguments: targets come from server configuration (approved
// destinations), never from the model.
type ToolDef struct {
	Name        string
	Description string
	CheckID     string
}

var registry = []ToolDef{
	{Name: "dns_resolve", Description: "Resolve the configured host; fails when local DNS or environment is wrong.", CheckID: "dns.resolve"},
	{Name: "tcp_connect", Description: "Dial the configured address; fails when the endpoint is unreachable.", CheckID: "tcp.connect"},
	{Name: "http_health", Description: "Fetch the configured health URL; fails when the service is down.", CheckID: "http.health"},
}

// Tools returns the model tool definitions.
func Tools() []agy.Tool {
	out := make([]agy.Tool, 0, len(registry))
	for _, td := range registry {
		out = append(out, agy.Tool{
			Type: "function",
			Function: agy.FunctionDef{
				Name:        td.Name,
				Description: td.Description,
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		})
	}
	return out
}

func checkForTool(name string) (string, bool) {
	for _, td := range registry {
		if td.Name == name {
			return td.CheckID, true
		}
	}
	return "", false
}

// Investigator executes bounded investigation loops.
type Investigator struct {
	checks   map[string]diagnostics.Check
	maxSteps int
	timeout  time.Duration
}

// NewInvestigator binds checks to configured targets.
func NewInvestigator(cfg config.Config) *Investigator {
	steps := cfg.InvestigateSteps
	if steps < 1 {
		steps = 5
	}
	timeout := cfg.CheckTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Investigator{
		checks: map[string]diagnostics.Check{
			"dns.resolve": diagnostics.NewDNSCheck(cfg.DNSHost),
			"tcp.connect": diagnostics.NewTCPCheck(cfg.TCPAddr),
			"http.health": diagnostics.NewHTTPCheck(cfg.HealthURL),
		},
		maxSteps: steps,
		timeout:  timeout,
	}
}

// Run investigates symptoms with model, returning the validated finding plus
// every collected check result.
func (in *Investigator) Run(ctx context.Context, model Model, symptoms string) (Finding, []evidence.Result, error) {
	ctx = ops.Task(ctx, 48000, "")
	messages := []agy.Message{
		{Role: agy.RoleSystem, Content: systemPrompt},
		{Role: agy.RoleUser, Content: privacy.Sanitize(symptoms)},
	}
	var results []evidence.Result
	var scenario string
	if script, ok := model.(*ScriptedModel); ok {
		scenario = script.scenario
	}
	executed := map[string]evidence.Outcome{}
	for range in.maxSteps {
		reply, err := model.Complete(ctx, messages, Tools())
		if err != nil {
			return Finding{}, results, err
		}
		messages = append(messages, reply)
		if len(reply.ToolCalls) == 0 {
			return validateFinding(reply.Content, executed), results, nil
		}
		for _, tc := range reply.ToolCalls {
			content, res := in.executeTool(ctx, tc, scenario)
			if res != nil {
				results = append(results, *res)
				executed[res.CheckID] = res.Outcome
			}
			messages = append(messages, agy.Message{Role: agy.RoleTool, ToolCallID: tc.ID, Content: content})
		}
	}
	return Finding{
		Diagnosis: DiagnosisInsufficient,
		Summary:   "step budget exhausted before a finding; see collected evidence",
		Evidence:  executedIDs(executed),
	}, results, nil
}

func (in *Investigator) executeTool(ctx context.Context, tc agy.ToolCall, scenario string) (string, *evidence.Result) {
	checkID, ok := checkForTool(tc.Function.Name)
	if !ok {
		return `{"error":"unknown tool"}`, nil
	}
	var res evidence.Result
	if scenario != "" {
		var err error
		res, err = diagnostics.FixtureResult(scenario, checkID)
		if err != nil {
			return `{"error":"fixture unavailable"}`, nil
		}
	} else {
		check := in.checks[checkID]
		if check == nil {
			return `{"error":"check unavailable"}`, nil
		}
		tctx, cancel := context.WithTimeout(ctx, in.timeout)
		defer cancel()
		res = check.Run(tctx)
	}
	data, err := json.Marshal(res)
	if err != nil {
		return `{"error":"encode failed"}`, &res
	}
	return string(data), &res
}

// validateFinding parses the final message and enforces the evidence rule:
// every cited check ID must have actually run, else the finding downgrades
// to insufficient-evidence.
func validateFinding(content string, executed map[string]evidence.Outcome) Finding {
	insufficient := func(summary string) Finding {
		return Finding{Diagnosis: DiagnosisInsufficient, Summary: summary, Evidence: executedIDs(executed)}
	}
	text := strings.TrimSpace(content)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	var f Finding
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &f); err != nil {
		return insufficient("model finding was not valid JSON; treating as insufficient evidence")
	}
	if !f.Diagnosis.valid() {
		return insufficient(fmt.Sprintf("unknown diagnosis %q; treating as insufficient evidence", f.Diagnosis))
	}
	if f.Diagnosis != DiagnosisInsufficient && (len(f.Evidence) == 0 || strings.TrimSpace(f.Summary) == "") {
		return insufficient("a conclusion requires a summary and cited check results")
	}
	failed := false
	for _, id := range f.Evidence {
		outcome, ok := executed[id]
		if !ok {
			return insufficient(fmt.Sprintf("finding cites unexecuted check %q; treating as insufficient evidence", id))
		}
		failed = failed || outcome == evidence.OutcomeFail
	}
	if (f.Diagnosis == DiagnosisLocalFailure || f.Diagnosis == DiagnosisOutage) && !failed {
		return insufficient("a fault requires a cited failed check")
	}
	if f.Diagnosis == DiagnosisHealthy {
		for _, outcome := range executed {
			if outcome != evidence.OutcomePass {
				return insufficient("not all checks passed")
			}
		}
	}
	return f
}

func executedIDs(executed map[string]evidence.Outcome) []string {
	ids := make([]string, 0, len(executed))
	for id := range executed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
