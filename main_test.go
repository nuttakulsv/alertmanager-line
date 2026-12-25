package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const token = "0123456789abcdef"

type sent struct {
	path, key string
	body      map[string]any
}

// start runs the service against a fake LINE that answers with statuses in order, then 200.
func start(t *testing.T, statuses ...int) (*server, *httptest.Server, *[]sent) {
	t.Helper()
	var got []sent
	var mu sync.Mutex
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer line-token" {
			t.Error("wrong token sent to LINE")
		}
		switch r.URL.Path {
		case "/v2/bot/message/quota":
			fmt.Fprint(w, `{"type":"limited","value":300}`)
			return
		case "/v2/bot/message/quota/consumption":
			fmt.Fprint(w, `{"totalUsage":120}`)
			return
		}
		s := sent{path: r.URL.Path, key: r.Header.Get("X-Line-Retry-Key")}
		if err := json.NewDecoder(r.Body).Decode(&s.body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, s)
		if n := len(got); n <= len(statuses) {
			w.WriteHeader(statuses[n-1])
		}
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(fake.Close)
	for k, v := range map[string]string{"AUTH_TOKEN": token, "LINE_CHANNEL_ACCESS_TOKEN": "line-token", "LINE_TO": "Cgroup0001", "LINE_CHANNEL_SECRET": "shh", "LINE_API_URL": fake.URL} {
		t.Setenv(k, v)
	}
	s, err := fromEnv()
	if err != nil {
		t.Fatal(err)
	}
	s.line.wait = time.Millisecond
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return s, srv, &got
}

func post(t *testing.T, url, contentType, body string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func message(s sent) string {
	b, _ := json.Marshal(s.body["messages"])
	return string(b)
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("test/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAlertmanager(t *testing.T) {
	_, srv, got := start(t)
	if code, body := post(t, srv.URL+"/alert", "application/json", read(t, "alertmanager.json")); code != 200 {
		t.Fatal(code, body)
	}
	if len(*got) != 1 || (*got)[0].body["to"] != "Cgroup0001" || (*got)[0].path != "/v2/bot/message/push" {
		t.Fatalf("%+v", *got)
	}
	m := message((*got)[0])
	for _, want := range []string{`"type":"flex"`, "🔴 กำลังเกิด 2  ✅ หายแล้ว 1", "ดิสก์ใกล้เต็ม", "นาน 1 ชม. 5 นาที", "เริ่ม 25/12 21:30", "ดูกราฟ", "ปิดเสียง", "/#/silences/new?filter=%7Balertname%3D%22DiskFull%22"} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q in %s", want, m)
		}
	}
	if strings.Index(m, "DiskFull") > strings.Index(m, "HighLatency") || strings.Index(m, "HighLatency") > strings.LastIndex(m, "ServiceDown") {
		t.Error("want critical, then warning, then resolved")
	}
	if strings.Contains(m, "http://prometheus/") == false || strings.Contains(m, "not a link") {
		t.Error("good links stay, bad links go")
	}
}

func TestGrafana(t *testing.T) {
	_, srv, got := start(t)
	if code, body := post(t, srv.URL+"/alert", "application/json", read(t, "grafana.json")); code != 200 {
		t.Fatal(code, body)
	}
	m := message((*got)[0])
	for _, want := range []string{"https://grafana.example.com/d/abc?viewPanel=2", "https://grafana.example.com/alerting/silence/new"} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q in %s", want, m)
		}
	}
}

func TestManyAlerts(t *testing.T) {
	s, _, _ := start(t)
	long := strings.Repeat("ยาวมาก😀", 2000)
	p := payload{ExternalURL: "http://alertmanager:9093"}
	for range 50 {
		p.Alerts = append(p.Alerts, alert{Labels: map[string]string{"alertname": long, "instance": long}, Annotations: map[string]string{"summary": long, "description": long}})
		for _, k := range []string{"job", "namespace", "pod", "service", "env"} {
			p.Alerts[len(p.Alerts)-1].Labels[k] = long
		}
		p.Alerts[len(p.Alerts)-1].GeneratorURL = "http://x/" + strings.Repeat("a", 980)
		p.Alerts[len(p.Alerts)-1].SilenceURL = "http://x/" + strings.Repeat("b", 980)
	}
	b, _ := json.Marshal(s.flex(p)["contents"])
	cards := strings.Count(string(b), `"type":"bubble"`) - 1
	if cards < 5 || cards > maxCards {
		t.Errorf("%d cards", cards)
	}
	if len(b) > 50_000 { // the most LINE takes for a carousel
		t.Errorf("%d bytes", len(b))
	}
	if !strings.Contains(string(b), fmt.Sprintf("และอีก %d รายการ", 50-cards)) {
		t.Error("does not say how many were left out")
	}
	few := payload{Alerts: p.Alerts[:1], TruncatedAlerts: 95}
	flex, _ := json.Marshal(s.flex(few))
	text, _ := json.Marshal(s.text(few))
	if !strings.Contains(string(flex), "และอีก 95 รายการ") || !strings.Contains(string(text), "และอีก 95 รายการ") {
		t.Error("alerts the sender left out are not mentioned")
	}
}

func TestLineNotifyScripts(t *testing.T) {
	for _, c := range [][2]string{
		{"application/x-www-form-urlencoded", "message=%E0%B8%AA%E0%B8%B3%E0%B8%A3%E0%B8%AD%E0%B8%87%E0%B9%80%E0%B8%AA%E0%B8%A3%E0%B9%87%E0%B8%88"},
		{"multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"message\"\r\n\r\nสำรองเสร็จ\r\n--x--\r\n"},
	} {
		_, srv, got := start(t)
		code, body := post(t, srv.URL+"/api/notify", c[0], c[1])
		if code != 200 || strings.TrimSpace(body) != `{"message":"ok","status":200}` {
			t.Fatal(code, body)
		}
		if m := message((*got)[0]); m != `[{"text":"สำรองเสร็จ","type":"text"}]` {
			t.Error(m)
		}
	}
	_, srv, got := start(t)
	if code, _ := post(t, srv.URL+"/api/notify", "application/x-www-form-urlencoded", "message="); code != 400 || len(*got) != 0 {
		t.Error("an empty message must not be sent")
	}
}

func TestDelivery(t *testing.T) {
	for name, c := range map[string]struct {
		line         []int
		want, pushes int
	}{
		"retries a server error":       {[]int{500, 503}, 200, 3},
		"retries a burst limit":        {[]int{429}, 200, 2},
		"already accepted":             {[]int{500, 409}, 200, 2},
		"gives up":                     {[]int{500, 500, 500, 500}, 502, 4},
		"wrong LINE token, no retries": {[]int{401}, 422, 1},
		"card refused, text sent":      {[]int{400}, 200, 2},
		"card and text refused":        {[]int{400, 400}, 422, 2},
	} {
		t.Run(name, func(t *testing.T) {
			_, srv, got := start(t, c.line...)
			code, body := post(t, srv.URL+"/alert", "application/json", read(t, "alertmanager.json"))
			if code != c.want || len(*got) != c.pushes {
				t.Fatal(code, len(*got), body)
			}
			first, last := (*got)[0], (*got)[len(*got)-1]
			if c.line[0] == 400 {
				if !strings.Contains(message(last), `"type":"text"`) || strings.Contains(message(last), "bubble") || first.key == last.key {
					t.Error("want a new plain message", message(last))
				}
			} else if first.key == "" || first.key != last.key {
				t.Error("retries must share one key")
			}
		})
	}
}

func TestSeveralRecipients(t *testing.T) {
	s, srv, got := start(t)
	s.to = []string{"Uup", "Cdown"}
	real, down := s.line.http.Transport, true
	s.line.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if down && strings.Contains(string(body), "Cdown") {
			return nil, io.ErrUnexpectedEOF
		}
		if real == nil {
			real = http.DefaultTransport
		}
		return real.RoundTrip(r)
	})
	good := read(t, "alertmanager.json")
	if code, _ := post(t, srv.URL+"/alert", "application/json", good); code != 502 || len(*got) != 1 {
		t.Fatal("Alertmanager must hear that someone was missed", code, len(*got))
	}
	down = false
	if code, _ := post(t, srv.URL+"/alert", "application/json", good); code != 200 || len(*got) != 3 {
		t.Fatal(code, len(*got))
	}
	keys := map[string][]string{}
	for _, g := range *got {
		keys[g.body["to"].(string)] = append(keys[g.body["to"].(string)], g.key)
	}
	if k := keys["Uup"]; len(k) != 2 || k[0] != k[1] {
		t.Error("the second delivery needs the same key, or this person gets it twice", keys)
	}
	post(t, srv.URL+"/alert", "application/json", good)
	if last := (*got)[len(*got)-1]; last.key == keys[last.body["to"].(string)][0] {
		t.Error("after a success the same alert is a reminder and must get through")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPermanent(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&apiError{429, `{"message":"You have reached your monthly limit."}`}, true}, {&apiError{429, `{"message":"The API rate limit has been exceeded. Try again later."}`}, false},
		{&apiError{401, ""}, true}, {&apiError{500, ""}, false}, {io.ErrUnexpectedEOF, false},
	} {
		if permanent(c.err) != c.want {
			t.Error(c.err)
		}
	}
}

func TestRefusals(t *testing.T) {
	_, srv, got := start(t)
	good := read(t, "alertmanager.json")
	for _, c := range []struct {
		path, body, auth string
		want             int
	}{
		{"/alert", good, "Bearer wrong", 401}, {"/alert", good, "", 401}, {"/api/notify", "message=x", "Bearer ", 401},
		{"/alert", "{", "Bearer " + token, 400}, {"/alert", `{"alerts":[]}`, "Bearer " + token, 400}, {"/line/webhook", "{}", "", 401},
	} {
		if code, _ := post(t, srv.URL+c.path, "application/json", c.body, "Authorization", c.auth); code != c.want {
			t.Errorf("%s %q: got %d", c.path, c.auth, code)
		}
	}
	if len(*got) != 0 {
		t.Error("something was sent")
	}
	for k, v := range map[string]string{"AUTH_TOKEN": "short", "LINE_CHANNEL_ACCESS_TOKEN": "", "MESSAGE_LANG": "fr", "TZ": "Mars/Base"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := fromEnv(); err == nil {
				t.Errorf("%s=%q accepted", k, v)
			}
		})
	}
}

func TestFindingTheID(t *testing.T) {
	s, srv, got := start(t)
	body := `{"events":[{"type":"message","replyToken":"r1","source":{"type":"group","groupId":"C123","userId":"U9"},"message":{"type":"text","text":" ID "}},{"type":"message","replyToken":"r2","source":{"userId":"U9"},"message":{"text":"hello"}}]}`
	mac := hmac.New(sha256.New, []byte("shh"))
	mac.Write([]byte(body))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if code, _ := post(t, srv.URL+"/line/webhook", "application/json", body, "X-Line-Signature", sig); code != 200 {
		t.Fatal(code)
	}
	s.replies.Wait()
	if len(*got) != 1 || (*got)[0].path != "/v2/bot/message/reply" || (*got)[0].body["replyToken"] != "r1" || !strings.Contains(message((*got)[0]), "C123") {
		t.Fatalf("%+v", *got)
	}
	if code, _ := post(t, srv.URL+"/line/webhook", "application/json", body+" ", "X-Line-Signature", sig); code != 401 {
		t.Error("edited body accepted")
	}
}

func TestMetrics(t *testing.T) {
	s, srv, _ := start(t)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if limit, used, err := s.line.quota(gone); limit != 300 || used != 120 || err != nil {
		t.Error("a scraper that hung up spoiled the shared quota", limit, used, err)
	}
	post(t, srv.URL+"/api/notify", "application/x-www-form-urlencoded", "message=x")
	res, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	for _, want := range []string{"\nline_messages_sent_total 1\n", "\nline_quota_used 120\n", "\nline_quota_limit 300\n", "\nline_messages_failed_total 0\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
}

func TestClip(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{{"abc", 3, "abc"}, {"abcd", 3, "ab…"}, {"😀😀", 4, "😀😀"}, {"😀😀😀", 4, "😀…"}, {"", 3, ""}} {
		if got := clip(c.in, c.n); got != c.want {
			t.Errorf("clip(%q, %d) = %q", c.in, c.n, got)
		}
	}
}
