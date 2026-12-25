package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// payload is the part of the webhook that Alertmanager and Grafana have in common.
type payload struct {
	Alerts      []alert
	ExternalURL string
	// TruncatedAlerts is how many the sender left out because of its own limit.
	TruncatedAlerts int
}

type alert struct {
	Status       string
	Labels       map[string]string
	Annotations  map[string]string
	StartsAt     time.Time
	EndsAt       time.Time
	GeneratorURL string
	SilenceURL   string // Grafana only
	DashboardURL string // Grafana only
	PanelURL     string // Grafana only
}

type object = map[string]any

const (
	maxCards = 10     // LINE allows 12 in one carousel
	maxBytes = 50_000 // and this much JSON
)

var words = map[string]map[string]string{
	"th": {"firing": "กำลังเกิด", "resolved": "หายแล้ว", "critical": "วิกฤต", "warning": "เตือน", "info": "แจ้งให้ทราบ", "since": "เริ่ม", "lasted": "นาน", "graph": "ดูกราฟ", "silence": "ปิดเสียง", "more": "และอีก %d รายการ", "all": "ดูทั้งหมด", "alert": "แจ้งเตือน"},
	"en": {"firing": "Firing", "resolved": "Resolved", "critical": "critical", "warning": "warning", "info": "info", "since": "Since", "lasted": "Lasted", "graph": "Graph", "silence": "Silence", "more": "and %d more", "all": "See all", "alert": "Alert"},
}

func (s *server) word(k string) string { return cmp.Or(words[s.lang][k], k) }

func (a alert) resolved() bool { return a.Status == "resolved" }
func (a alert) name() string   { return cmp.Or(a.Labels["alertname"], "alert") }

func (a alert) severity() string {
	switch v := strings.ToLower(cmp.Or(a.Labels["severity"], a.Labels["priority"])); v {
	case "critical", "page", "error", "high", "disaster":
		return "critical"
	case "info", "none", "low":
		return "info"
	default:
		return "warning"
	}
}

// sorted puts what needs attention first: firing before resolved, then by severity.
func sorted(in []alert) []alert {
	rank := func(a alert) int {
		r := map[string]int{"critical": 0, "warning": 1, "info": 2}[a.severity()]
		if a.resolved() {
			r += 3
		}
		return r
	}
	out := slices.Clone(in)
	slices.SortStableFunc(out, func(a, b alert) int { return cmp.Compare(rank(a), rank(b)) })
	return out
}

func (s *server) headline(alerts []alert) string {
	firing := 0
	for _, a := range alerts {
		if !a.resolved() {
			firing++
		}
	}
	var parts []string
	if firing > 0 {
		parts = append(parts, fmt.Sprintf("🔴 %s %d", s.word("firing"), firing))
	}
	if n := len(alerts) - firing; n > 0 {
		parts = append(parts, fmt.Sprintf("✅ %s %d", s.word("resolved"), n))
	}
	return strings.Join(parts, "  ")
}

func (s *server) when(a alert) string {
	if a.resolved() && a.EndsAt.After(a.StartsAt) {
		return s.word("lasted") + " " + s.duration(a.EndsAt.Sub(a.StartsAt))
	}
	return s.word("since") + " " + a.StartsAt.In(s.loc).Format("02/01 15:04")
}

func (s *server) duration(d time.Duration) string {
	units := []string{"d", "h", "m", "s"}
	if s.lang == "th" {
		units = []string{" วัน", " ชม.", " นาที", " วิ"}
	}
	sec := int(d.Seconds())
	n := []int{sec / 86400, sec / 3600 % 24, sec / 60 % 60, sec % 60}
	for i := range n {
		if n[i] == 0 {
			continue
		}
		out := fmt.Sprint(n[i], units[i])
		if i < 3 && n[i+1] > 0 {
			out += fmt.Sprint(" ", n[i+1], units[i+1])
		}
		return strings.ReplaceAll(out, "  ", " ")
	}
	return "0" + units[3]
}

func (s *server) text(p payload) object {
	alerts := sorted(p.Alerts)
	var b strings.Builder
	b.WriteString(s.headline(alerts))
	for i, a := range alerts {
		if i == maxCards {
			break
		}
		mark := map[string]string{"critical": "🔴", "warning": "🟠", "info": "🔵"}[a.severity()]
		if a.resolved() {
			mark = "✅"
		}
		fmt.Fprintf(&b, "\n\n%s %s", mark, clip(a.name(), 100))
		if d := a.detail(); d != "" {
			b.WriteString("\n" + clip(d, 300))
		}
		if about := a.about(); about != "" {
			b.WriteString("\n" + about)
		}
		b.WriteString("\n" + s.when(a))
	}
	if rest := max(0, len(alerts)-maxCards) + p.TruncatedAlerts; rest > 0 {
		b.WriteString("\n\n" + fmt.Sprintf(s.word("more"), rest))
	}
	return textMessage(b.String())
}

// about says where the alert comes from.
func (a alert) about() string {
	var out []string
	for _, k := range []string{"instance", "job", "namespace", "pod", "service", "env"} {
		if v := a.Labels[k]; v != "" {
			out = append(out, k+": "+clip(v, 80))
		}
	}
	return strings.Join(out, "\n")
}

func (a alert) detail() string {
	summary, description := strings.TrimSpace(a.Annotations["summary"]), strings.TrimSpace(a.Annotations["description"])
	if summary == "" || description == "" || summary == description {
		return cmp.Or(summary, description, strings.TrimSpace(a.Annotations["message"]))
	}
	return summary + "\n" + description
}

// flex returns as many cards as LINE accepts in one message.
func (s *server) flex(p payload) object {
	alerts := sorted(p.Alerts)
	for n := min(maxCards, len(alerts)); ; n-- {
		m := s.cards(p, alerts, n)
		if b, _ := json.Marshal(m["contents"]); len(b) <= maxBytes || n == 1 {
			return m
		}
	}
}

func (s *server) cards(p payload, alerts []alert, n int) object {
	var cards []any
	for _, a := range alerts[:n] {
		cards = append(cards, s.card(a, p.ExternalURL))
	}
	if rest := len(alerts) - n + p.TruncatedAlerts; rest > 0 {
		more := object{"type": "bubble", "size": "kilo", "body": box("vertical", label(fmt.Sprintf(s.word("more"), rest), "md", "#111111", "bold"))}
		if b := button(s.word("all"), p.ExternalURL); b != nil {
			more["footer"] = box("vertical", b)
		}
		cards = append(cards, more)
	}
	var contents any = object{"type": "carousel", "contents": cards}
	if len(cards) == 1 {
		contents = cards[0]
	}
	return object{"type": "flex", "altText": clip(s.headline(alerts)+" "+alerts[0].name(), 400), "contents": contents}
}

func (s *server) card(a alert, external string) any {
	// White text on each of these has a contrast of at least 4.5:1.
	color := map[string]string{"critical": "#C62828", "warning": "#A84300", "info": "#1565C0"}[a.severity()]
	state := s.word("firing") + " · " + s.word(a.severity())
	if a.resolved() {
		color, state = "#2E7D32", s.word("resolved")
	}
	body := []any{}
	if d := a.detail(); d != "" {
		body = append(body, label(clip(d, 400), "sm", "#111111", "regular"))
	}
	if about := a.about(); about != "" {
		body = append(body, label(about, "xs", "#555555", "regular"))
	}
	body = append(body, label(s.when(a), "xs", "#555555", "regular"))

	header := box("vertical", label(state, "xs", "#FFFFFF", "regular"), label(clip(a.name(), 120), "md", "#FFFFFF", "bold"))
	header["backgroundColor"] = color
	content := box("vertical", body...)
	content["spacing"] = "md"
	card := object{"type": "bubble", "size": "kilo", "header": header, "body": content}

	var buttons []any
	if b := button(s.word("graph"), cmp.Or(a.PanelURL, a.DashboardURL, a.GeneratorURL)); b != nil {
		buttons = append(buttons, b)
	}
	if !a.resolved() {
		if b := button(s.word("silence"), cmp.Or(a.SilenceURL, silenceURL(a, external))); b != nil {
			buttons = append(buttons, b)
		}
	}
	if len(buttons) > 0 {
		card["footer"] = box("horizontal", buttons...)
	}
	return card
}

// silenceURL opens the new-silence form of Alertmanager with this alert filled in.
func silenceURL(a alert, external string) string {
	if external == "" {
		return ""
	}
	var filter []string
	for _, k := range slices.Sorted(maps.Keys(a.Labels)) {
		filter = append(filter, fmt.Sprintf("%s=%q", k, a.Labels[k]))
	}
	query := strings.ReplaceAll(url.QueryEscape("{"+strings.Join(filter, ",")+"}"), "+", "%20")
	return strings.TrimSuffix(external, "/") + "/#/silences/new?filter=" + query
}

func textMessage(s string) object { return object{"type": "text", "text": clip(s, 5000)} }

func label(text, size, color, weight string) object {
	return object{"type": "text", "text": text, "size": size, "color": color, "weight": weight, "wrap": true}
}

func box(layout string, contents ...any) object {
	return object{"type": "box", "layout": layout, "contents": contents}
}

// button returns nil for links LINE would refuse, because one bad link rejects the whole message.
func button(text, link string) any {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(u.String()) > 1000 {
		return nil
	}
	return object{"type": "button", "height": "sm", "action": object{"type": "uri", "label": text, "uri": u.String()}}
}

// clip shortens to n UTF-16 units, which is how LINE counts.
func clip(s string, n int) string {
	if len(utf16.Encode([]rune(s))) <= n {
		return s
	}
	size := 1 // for the ellipsis
	for i, r := range s {
		size += utf16.RuneLen(r)
		if size > n {
			return s[:i] + "…"
		}
	}
	return s
}
