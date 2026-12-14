package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"pakka/internal/config"
)

// Operator-only entry point. No model or chat tool can invoke this command.
func rewardsCommand(ctx context.Context, cfg config.Config, args []string, in io.Reader, out io.Writer) error {
	usage := errors.New("usage: pakka rewards <missions|metrics> <actor-account-id> [<id> < definition.json]")
	if len(args) < 2 || len(args) > 3 || (args[0] != "missions" && args[0] != "metrics") || args[1] == "" {
		return usage
	}
	if cfg.RewardsURL == "" || cfg.RewardsAdminKey == "" {
		return errors.New("Rewards admin client not configured")
	}
	method, path := http.MethodGet, "/internal/v1/admin/"+args[0]
	var payload []byte
	if len(args) == 3 {
		if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`).MatchString(args[2]) {
			return usage
		}
		method, path = http.MethodPut, path+"/"+args[2]
		b, err := io.ReadAll(io.LimitReader(in, 65537))
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if len(b) > 65536 || json.Unmarshal(b, &fields) != nil {
			return errors.New("expected a single definition object up to 64 KiB")
		}
		required := []string{"daily_cap", "max_delta", "enabled"}
		if args[0] == "missions" {
			required = []string{"title", "kind", "metric", "target", "reward_points", "active", "auto_claim"}
		}
		for _, k := range required {
			if v, ok := fields[k]; !ok || string(v) == "null" {
				return fmt.Errorf("missing %s", k)
			}
		}
		if val, ok := fields["id"]; ok {
			var id string
			if json.Unmarshal(val, &id) != nil || id != args[2] {
				return errors.New("definition id mismatch")
			}
		}
		payload = b
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.RewardsURL+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("X-Admin-Actor", args[1])
	req.Header.Set("X-Admin-Key", cfg.RewardsAdminKey)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("Rewards request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Rewards rejected %s %s (HTTP %d)", method, args[0], resp.StatusCode)
	}
	if resp.StatusCode == 204 {
		return nil
	}
	_, err = io.Copy(out, resp.Body)
	return err
}
