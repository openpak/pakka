package main

import (
	"pakka/internal/discord"
	"pakka/internal/eshop"
	"strings"
	"time"
)

func supportChecks(mon *discord.Monitor, shop *eshop.Watcher) func(string, string, string) string {
	return func(subject, body, answer string) string {
		if mon != nil {
			for _, t := range mon.Snapshot() {
				if !t.ConfirmedDown || time.Since(t.Checked) > 5*time.Minute {
					continue
				}
				name := strings.ToLower(t.Name)
				relevant := strings.Contains(name, "account") && strings.Contains(answer, "05-link-account") ||
					strings.Contains(name, "matchmaking") && strings.Contains(answer, "08-fix-nat") ||
					strings.Contains(name, "shop") && strings.Contains(answer, "15-updating-games") ||
					strings.Contains(name, "connectivity") && strings.Contains(answer, "07-fix-2321")
				if relevant {
					note := "A related service is having trouble. Check https://status.openpak.org before changing settings."
					if !t.LastOK.IsZero() {
						note += " Last successful check was " + t.LastOK.UTC().Format("2 Jan 15:04 UTC") + "."
					}
					return note
				}
			}
		}
		if shop != nil && strings.Contains(answer, "15-updating-games") {
			for _, name := range []string{"mario kart 8 deluxe", "splatoon 2", "splatoon 3", "animal crossing new horizons", "super smash bros ultimate", "minecraft", "pico park"} {
				if (subject == name || strings.Contains(body, name) || name == "mario kart 8 deluxe" && (subject == "mk8d" || strings.Contains(body, "mk8d"))) && shop.Unavailable(name) {
					return "The shop may be missing this update. Send your game and installed version to support."
				}
			}
		}
		return ""
	}
}
