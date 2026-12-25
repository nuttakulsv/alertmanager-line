// alertmanager-line receives alerts from Prometheus Alertmanager and Grafana, and messages from
// scripts written for LINE Notify, and sends them to LINE through the Messaging API.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// deliveryTime covers four attempts of ten seconds with pauses between them.
const deliveryTime = 50 * time.Second

type server struct {
	line    *line
	to      []string
	token   string // what callers must present
	secret  string // LINE channel secret, for /line/webhook
	lang    string
	loc     *time.Location
	keys    retryKeys
	replies sync.WaitGroup
	sent    atomic.Int64
	failed  atomic.Int64
	refused atomic.Int64
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" { // the image has no shell or curl
		res, err := http.Get("http://localhost:" + env("PORT", "8080") + "/healthz")
		if err != nil || res.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	s, err := fromEnv()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
	srv := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: s.routes(), ReadTimeout: 10 * time.Second, WriteTimeout: deliveryTime + 10*time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		wait, cancel := context.WithTimeout(context.Background(), deliveryTime+5*time.Second)
		defer cancel()
		done <- srv.Shutdown(wait) // let alerts that are on their way finish
	}()
	slog.Info("listening", "addr", srv.Addr, "recipients", len(s.to))
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error(err.Error())
		os.Exit(1)
	}
	err = <-done
	s.replies.Wait()
	if err != nil {
		slog.Error("stopped before every alert was sent", "error", err)
		os.Exit(1)
	}
}

func fromEnv() (*server, error) {
	s := &server{token: os.Getenv("AUTH_TOKEN"), secret: os.Getenv("LINE_CHANNEL_SECRET"), lang: env("MESSAGE_LANG", "th")}
	s.line = &line{token: os.Getenv("LINE_CHANNEL_ACCESS_TOKEN"), api: strings.TrimSuffix(env("LINE_API_URL", "https://api.line.me"), "/"), wait: time.Second,
		http: &http.Client{Timeout: 10 * time.Second}}
	for _, id := range strings.Split(os.Getenv("LINE_TO"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			s.to = append(s.to, id)
		}
	}
	switch {
	case s.line.token == "":
		return nil, errors.New("LINE_CHANNEL_ACCESS_TOKEN is required")
	case len(s.token) < 16:
		return nil, errors.New("AUTH_TOKEN is required and needs at least 16 characters, try: openssl rand -hex 24")
	case len(s.to) == 0 && s.secret == "":
		return nil, errors.New("LINE_TO is required. If you do not know the ID yet, set LINE_CHANNEL_SECRET and see the README")
	case s.lang != "th" && s.lang != "en":
		return nil, errors.New("MESSAGE_LANG must be th or en")
	}
	var err error
	s.loc, err = time.LoadLocation(env("TZ", "Asia/Bangkok"))
	return s, err
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /alert", s.auth(s.alert))
	mux.HandleFunc("POST /api/notify", s.auth(s.notify))
	mux.HandleFunc("POST /line/webhook", s.webhook)
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	return mux
}

func (s *server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			s.refused.Add(1)
			reply(w, http.StatusUnauthorized, "Invalid access token")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		next(w, r)
	}
}

// alert takes the webhook of Alertmanager, or of Grafana, which uses the same shape.
func (s *server) alert(w http.ResponseWriter, r *http.Request) {
	var p payload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil || len(p.Alerts) == 0 {
		reply(w, http.StatusBadRequest, "expected an Alertmanager or Grafana webhook with at least one alert")
		return
	}
	s.deliver(w, r, s.flex(p), s.text(p))
}

// notify answers like https://notify-api.line.me/api/notify did.
func (s *server) notify(w http.ResponseWriter, r *http.Request) {
	msg := strings.TrimSpace(r.FormValue("message")) // reads both urlencoded and multipart
	if msg == "" {
		reply(w, http.StatusBadRequest, "message: may not be empty")
		return
	}
	s.deliver(w, r, nil, textMessage(msg))
}

// deliver sends rich to everyone, or plain where LINE will not take rich.
func (s *server) deliver(w http.ResponseWriter, r *http.Request, rich, plain object) {
	if len(s.to) == 0 {
		reply(w, http.StatusServiceUnavailable, "LINE_TO is not set")
		return
	}
	// Keep going if the caller hangs up: a half-sent alert is worse than a late one.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), deliveryTime)
	defer cancel()

	errs := make([]error, len(s.to))
	var wg sync.WaitGroup
	for i, to := range s.to {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.send(ctx, to, rich, plain)
		}()
	}
	wg.Wait()

	status, message := http.StatusOK, "ok"
	for i, err := range errs {
		if err == nil {
			s.sent.Add(1)
			continue
		}
		s.failed.Add(1)
		slog.Error("not delivered", "to", mask(s.to[i]), "error", err)
		if status == http.StatusOK || !permanent(err) {
			message = err.Error()
		}
		if !permanent(err) {
			status = http.StatusBadGateway // Alertmanager tries again after a 5xx
		} else if status == http.StatusOK {
			status = http.StatusUnprocessableEntity // and gives up after a 4xx
		}
	}
	if status != http.StatusBadGateway && r.Context().Err() == nil {
		// The caller knows the outcome, so the same message arriving later is a new one.
		for _, to := range s.to {
			s.keys.forget(to, rich)
			s.keys.forget(to, plain)
		}
	}
	reply(w, status, message)
}

func (s *server) send(ctx context.Context, to string, rich, plain object) error {
	if rich == nil {
		return s.line.push(ctx, s.keys.get(to, plain), to, plain)
	}
	err := s.line.push(ctx, s.keys.get(to, rich), to, rich)
	if e := (*apiError)(nil); errors.As(err, &e) && e.status == http.StatusBadRequest {
		slog.Warn("LINE refused the card, sending plain text", "error", err)
		return s.line.push(ctx, s.keys.get(to, plain), to, plain)
	}
	return err
}

// webhook answers "id" with the ID to put in LINE_TO. LINE calls it when someone writes to the bot.
func (s *server) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	mac := hmac.New(sha256.New, []byte(s.secret))
	mac.Write(body)
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-Line-Signature"))
	if err != nil || s.secret == "" || !hmac.Equal(sig, mac.Sum(nil)) {
		s.refused.Add(1)
		reply(w, http.StatusUnauthorized, "bad signature")
		return
	}
	var in struct {
		Events []struct {
			Type, ReplyToken string
			Source           struct{ GroupID, RoomID, UserID string }
			Message          struct{ Text string }
		}
	}
	if json.Unmarshal(body, &in) != nil {
		reply(w, http.StatusBadRequest, "expected JSON")
		return
	}
	for _, e := range in.Events {
		if e.Type != "message" || !strings.EqualFold(strings.TrimSpace(e.Message.Text), "id") {
			continue
		}
		id := e.Source.UserID
		if e.Source.RoomID != "" {
			id = e.Source.RoomID
		}
		if e.Source.GroupID != "" {
			id = e.Source.GroupID
		}
		s.replies.Add(1)
		go func() { // LINE wants its answer within two seconds
			defer s.replies.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.line.reply(ctx, e.ReplyToken, textMessage(id)); err != nil {
				slog.Error("could not reply", "error", err)
			}
		}()
	}
	reply(w, http.StatusOK, "ok")
}

func (s *server) metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	metric := func(name, kind, help string, v int64) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %d\n", name, help, name, kind, name, v)
	}
	metric("line_messages_sent_total", "counter", "Messages LINE accepted, one per recipient ID.", s.sent.Load())
	metric("line_messages_failed_total", "counter", "Messages LINE did not accept after retries.", s.failed.Load())
	metric("line_requests_refused_total", "counter", "Requests with a wrong token or signature.", s.refused.Load())
	if limit, used, err := s.line.quota(r.Context()); err != nil {
		slog.Warn("could not read the LINE quota", "error", err)
	} else {
		metric("line_quota_used", "gauge", "Messages counted by LINE this month. A group counts once per member.", used)
		if limit >= 0 { // absent on plans without a limit
			metric("line_quota_limit", "gauge", "Messages allowed by LINE this month.", limit)
		}
	}
}

func reply(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "message": message})
}

func mask(id string) string {
	if len(id) < 8 {
		return "***"
	}
	return id[:4] + "***"
}
