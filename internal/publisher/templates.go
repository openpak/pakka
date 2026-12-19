package publisher

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// A template turns checked facts into text. Auto-published posts can only
// use these: the wording is fixed here, the facts are validated, so no
// free text (and no model output) reaches a player unreviewed.
type template struct {
	required []string
	render   func(f Facts) (title, body string)
}

// maxFact bounds one fact value.
const maxFact = 80

var templates = map[string]map[string]template{
	CatNewsMirror: {"article": {
		required: []string{"title", "body"},
		render:   func(f Facts) (string, string) { return f["title"], f["body"] },
	}},
	CatSplatfest: {
		"announced": {
			required: []string{"game", "event", "start"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("A new %s Splatfest is coming: %s! Starts %s.", f["game"], f["event"], f["start"])
				if t := f["teams"]; t != "" && !strings.EqualFold(f["event"], t) {
					body = fmt.Sprintf("A new %s Splatfest is coming: %s (%s)! Starts %s.", f["game"], f["event"], t, f["start"])
				} else if strings.EqualFold(f["event"], f["game"]+" Splatfest") {
					body = fmt.Sprintf("A new %s Splatfest is coming! Starts %s.", f["game"], f["start"])
				}
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				return "Splatfest announced", body
			},
		},
		"started": {
			required: []string{"game", "event"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("The %s Splatfest (%s) is live now!", f["game"], f["event"])
				if t := f["teams"]; t != "" && !strings.EqualFold(f["event"], t) {
					body = fmt.Sprintf("The %s Splatfest (%s: %s) is live now!", f["game"], f["event"], t)
				} else if strings.EqualFold(f["event"], f["game"]+" Splatfest") {
					body = fmt.Sprintf("The %s Splatfest is live now!", f["game"])
				}
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				return "Splatfest live", body
			},
		},
		"halftime": {
			required: []string{"game", "event", "leader"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("%s leads at halftime in the %s %s Splatfest!", f["leader"], f["game"], f["event"])
				if strings.EqualFold(f["event"], f["game"]+" Splatfest") {
					body = fmt.Sprintf("%s leads at halftime in the %s Splatfest!", f["leader"], f["game"])
				}
				if s := f["score"]; s != "" {
					body += " Score: " + s + "."
				}
				return "Splatfest halftime", body
			},
		},
		"result": {
			required: []string{"event", "winner"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("%s won the %s Splatfest!", f["winner"], f["event"])
				if s := f["score"]; s != "" {
					body += " Final score: " + s + "."
				}
				if g := f["game"]; g != "" {
					body += " Game: " + g + "."
				}
				return "Splatfest results", body
			},
		},
	},
	CatTournament: {
		"announced": {
			required: []string{"game", "event", "start"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("A new %s cup is scheduled: %s! Starts %s.", f["game"], f["event"], f["start"])
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				if d := f["detail"]; d != "" {
					body += " " + d
				}
				return "Cup scheduled", body
			},
		},
		"started": {
			required: []string{"game", "event"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("%s cup %s is live now!", f["game"], f["event"])
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				if d := f["detail"]; d != "" {
					body += " " + d
				}
				return "Cup live", body
			},
		},
		"result": {
			required: []string{"game", "event"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("%s cup %s has concluded.", f["game"], f["event"])
				if w := f["winner"]; w != "" {
					body = fmt.Sprintf("%s won %s (%s)!", w, f["event"], f["game"])
				}
				if s := f["score"]; s != "" {
					body += " Final score: " + s + "."
				}
				return "Cup results", body
			},
		},
		"winner": {
			required: []string{"tournament", "winner"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("%s won %s!", f["winner"], f["tournament"])
				if g := f["game"]; g != "" {
					body += " Game: " + g + "."
				}
				return "Tournament winner", body
			},
		},
	},
	CatLiveEvent: {
		"announced": {
			required: []string{"game", "event", "start"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("A new %s event is coming: %s! Starts %s.", f["game"], f["event"], f["start"])
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				if d := f["detail"]; d != "" {
					body += " " + d
				}
				return "Live event announced", body
			},
		},
		"started": {
			required: []string{"game", "event"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("The %s event (%s) is live now!", f["game"], f["event"])
				if e := f["end"]; e != "" {
					body += " Ends " + e + "."
				}
				if d := f["detail"]; d != "" {
					body += " " + d
				}
				return "Live event active", body
			},
		},
		"result": {
			required: []string{"game", "event"},
			render: func(f Facts) (string, string) {
				body := fmt.Sprintf("The %s event (%s) has wrapped up.", f["game"], f["event"])
				if w := f["winner"]; w != "" {
					body = fmt.Sprintf("%s won the %s event (%s)!", w, f["event"], f["game"])
				}
				if s := f["score"]; s != "" {
					body += " Results: " + s + "."
				}
				return "Live event results", body
			},
		},
	},
	CatCourse: {"featured": {
		required: []string{"course", "creator"},
		render: func(f Facts) (string, string) {
			body := fmt.Sprintf("Featured course: %s by %s.", f["course"], f["creator"])
			if g := f["game"]; g != "" {
				body += " Game: " + g + "."
			}
			return "Featured course", body
		},
	}},
}

var factHexTitleIDRe = regexp.MustCompile(`(?i)\b(?:0100|000500|000400|01fe)[0-9a-f]{10,12}\b`)

// cleanFact normalises one fact and refuses control characters, links,
// mentions, and raw hex console title IDs: a template takes clean player
// names, never URLs or internal IDs.
func cleanFact(key, v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("fact %q has control characters", key)
		}
	}
	lower := strings.ToLower(v)
	if strings.Contains(lower, "http") || strings.Contains(lower, "www.") || strings.Contains(lower, "discord.gg/") || strings.Contains(v, "@") {
		return "", fmt.Errorf("fact %q contains a link or mention", key)
	}
	if factHexTitleIDRe.MatchString(v) {
		return "", fmt.Errorf("fact %q contains a raw title ID", key)
	}
	return v, nil
}

// mirrorText matches the console post alphabet accepted by OpenVerse.
// Compose accents first and separate words where unsupported symbols occur.
func mirrorText(s string) string {
	const symbols = "$^¨←→↑↓√|¦⇒⇔¤¢€£¥™©®+×÷=±∞`΄΅˘˙¸˛~˜°¹²³♭♪¬¯¼½¾♡♥●◆■▲▼☆★♀♂<>"
	text := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsPunct(r) || ('0' <= r && r <= '9') || strings.ContainsRune(symbols, r) {
			return r
		}
		return ' '
	}, norm.NFC.String(s))
	return strings.Join(strings.Fields(text), " ")
}

// RenderTemplate validates the facts and fills the template.
func RenderTemplate(category, name string, facts Facts) (title, body string, err error) {
	t, ok := templates[category][name]
	if !ok {
		return "", "", fmt.Errorf("%w: no template %q for category %q", ErrBadAction, name, category)
	}
	clean := Facts{}
	// News mirror text is already published News copy, which may carry
	// links; the other templates take short player-supplied names.
	for k, v := range facts {
		if category == CatNewsMirror {
			clean[k] = mirrorText(v)
			continue
		}
		cv, err := cleanFact(k, v)
		if err != nil {
			return "", "", fmt.Errorf("%w: %v", ErrBadAction, err)
		}
		if utf8.RuneCountInString(cv) > maxFact {
			return "", "", fmt.Errorf("%w: fact %q is longer than %d", ErrBadAction, k, maxFact)
		}
		clean[k] = cv
	}
	for _, k := range t.required {
		if clean[k] == "" {
			return "", "", fmt.Errorf("%w: template %s/%s needs fact %q", ErrBadAction, category, name, k)
		}
	}
	title, body = t.render(clean)
	return title, body, nil
}
