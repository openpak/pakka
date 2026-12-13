// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Only enabled on the private Podman bridge. The host gateway and a
// title's own container are the only additional plaintext destinations.
func networkOrigin(u *url.URL, title string) bool {
	if u == nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	if u.Scheme == "unix" {
		return u.Host == title && nexSlug.MatchString(title)
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "127.0.0.1" || host == "::1" {
		return true
	}
	if os.Getenv("PAKKA_NETWORK_PODMAN") != "1" || u.Port() == "" {
		return false
	}
	return host == "host.containers.internal" || host == "openpak-"+title
}

var nexSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)

// Never construct a destination from chat or pass raw backend output to Discord.
func (b *Bot) cmdNetwork(ctx context.Context, in Incoming, args []string) string {
	if !b.ops[in.ChannelID] || !b.isStaff(in) {
		return "network diagnostics require staff access in an ops channel"
	}
	if len(args) != 1 || !nexSlug.MatchString(args[0]) {
		return "usage: network <title-slug>"
	}
	var targets map[string]string
	key := os.Getenv("PAKKA_NETWORK_DIAGNOSTICS_KEY")
	if len(key) < 32 || json.Unmarshal([]byte(os.Getenv("PAKKA_NETWORK_TARGETS")), &targets) != nil {
		return "Network diagnostics are not configured"
	}
	title := args[0]
	u, err := url.Parse(targets[title])
	if err != nil || !networkOrigin(u, title) {
		return "no configured network target for this title"
	}
	transport := &http.Transport{DisableKeepAlives: true}
	localSocket := u.Scheme == "unix"
	if localSocket {
		path := filepath.Join("/run/openpak-net", title, "counters.sock")
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", path)
		}
		u.Scheme, u.Host = "http", "localhost"
	}
	u.Path = "/internal/network"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "invalid diagnostics target"
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return "Network diagnostics unavailable"
	}
	defer res.Body.Close()
	var data struct {
		Title     string
		Transport string
		Counters  map[string]uint64
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 16384)).Decode(&data) != nil || !matchesNetworkTitle(title, data.Title, data.Transport, localSocket) || len(data.Counters) == 0 {
		return "Network diagnostics unavailable"
	}
	n := data.Counters
	switch data.Transport {
	case "ice":
		return fmt.Sprintf("**%s** • ICE credentials since start • %d shared / %d local / %d allocation failures. Issuance does not confirm TURN traffic.", title, n["ice_shared"], n["ice_local"], n["ice_failed"])
	case "natneg":
		return fmt.Sprintf("**%s** • Wii/DS NATNEG reports since start • %d succeeded / %d failed / %d malformed", title, n["punch_ok"], n["punch_failed"], n["invalid_reports"])
	case "nex":
		return fmt.Sprintf("**%s** • NEX since start • %d NAT property reports / %d traversal successes / %d traversal failures / %d relay requests", title, n["properties"], n["punch_ok"], n["punch_failed"], n["native_requests"])
	case "switch-nex":
	default:
		return "unsupported network diagnostics response"
	}
	return fmt.Sprintf("**%s** • since server start\nLogins %d accepted / %d refused • rooms created %d • joins %d\nNAT filter skips %d • relay admissions %d\nProbe pushes %d sent / %d failed • client traversal reports %d OK / %d failed\nNative relay requests %d • verified paths attached %d • unavailable %d • probe paths %d • service errors %d\nActive relay pairs %d • %d bytes forwarded / %d packets dropped\nCurrently shared rooms %d • oldest room %ds (lobby age only)", title, n["login_ok"], n["login_failed"], n["rooms_created"], n["joins"], n["nat_rejected"], n["relay_admitted"], n["probe_sent"], n["probe_failed"], n["punch_ok"], n["punch_failed"], n["native_requests"], n["relay_bound"], n["relay_missing"], n["relay_probes"], n["relay_errors"], n["active_pairs"], n["forwarded_bytes"], n["dropped_packets"], n["shared_rooms"], n["oldest_room_seconds"])
}

// Both Terraria processes report "terraria". Only the private Wii U
// socket can answer for the platform-qualified command.
func matchesNetworkTitle(slug, title, transport string, localSocket bool) bool {
	if slug == "terraria-wiiu" {
		return localSocket && transport == "nex" && title == "terraria"
	}
	return title == slug
}
