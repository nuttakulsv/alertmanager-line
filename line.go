package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type line struct {
	token string
	api   string
	http  *http.Client
	wait  time.Duration // before the first retry, doubled each time

	mu        sync.Mutex
	quotaNext time.Time
	quotaMax  int64
	quotaUsed int64
	quotaErr  error
}

type apiError struct {
	status int
	body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("LINE answered %d: %s", e.status, e.body) }

// permanent reports whether sending the same thing again would fail the same way.
func permanent(err error) bool {
	var e *apiError
	if !errors.As(err, &e) {
		return false
	}
	if e.status == http.StatusTooManyRequests {
		return strings.Contains(e.body, "monthly limit") // otherwise it is a burst, which passes
	}
	return e.status < 500
}

// push tries four times. All attempts share a retry key, so LINE delivers the message once
// even when it accepted an attempt whose answer never reached us.
func (l *line) push(ctx context.Context, key, to string, message any) error {
	var err error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("gave up: %w", err)
			case <-time.After(l.wait << (attempt - 1)):
			}
		}
		err = l.call(ctx, "POST", "/v2/bot/message/push", map[string]any{"to": to, "messages": []any{message}}, key, nil)
		if e := (*apiError)(nil); errors.As(err, &e) && e.status == http.StatusConflict {
			return nil // an earlier attempt was accepted
		}
		if err == nil || permanent(err) {
			return err
		}
	}
	return err
}

func (l *line) reply(ctx context.Context, replyToken string, message any) error {
	return l.call(ctx, "POST", "/v2/bot/message/reply", map[string]any{"replyToken": replyToken, "messages": []any{message}}, "", nil)
}

// quota is cached for five minutes so that scraping does not turn into traffic to LINE, and a failure
// for 30 seconds. limit is -1 when there is none.
func (l *line) quota(ctx context.Context) (limit, used int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Now().After(l.quotaNext) {
		// Everyone shares the result, so a scraper that hangs up must not spoil it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var q struct {
			Type  string
			Value int64
		}
		var c struct{ TotalUsage int64 }
		l.quotaErr = l.call(ctx, "GET", "/v2/bot/message/quota", nil, "", &q)
		if l.quotaErr == nil {
			l.quotaErr = l.call(ctx, "GET", "/v2/bot/message/quota/consumption", nil, "", &c)
		}
		if l.quotaErr != nil {
			l.quotaNext = time.Now().Add(30 * time.Second)
			return 0, 0, l.quotaErr
		}
		l.quotaNext, l.quotaMax, l.quotaUsed = time.Now().Add(5*time.Minute), q.Value, c.TotalUsage
		if q.Type != "limited" {
			l.quotaMax = -1
		}
	}
	return l.quotaMax, l.quotaUsed, l.quotaErr
}

func (l *line) call(ctx context.Context, method, path string, in any, retryKey string, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.api+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	req.Header.Set("Content-Type", "application/json")
	if retryKey != "" {
		req.Header.Set("X-Line-Retry-Key", retryKey)
	}
	res, err := l.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return &apiError{res.StatusCode, clip(string(answer), 500)}
	}
	if out != nil {
		return json.Unmarshal(answer, out)
	}
	return nil
}

// retryKeys remembers the key of every message whose delivery the caller may repeat, because it
// failed for someone or the caller stopped waiting. LINE then skips those who already have it.
type retryKeys struct {
	mu sync.Mutex
	m  map[[32]byte]retryKey
}

type retryKey struct {
	id string
	at time.Time
}

const retryWindow = 15 * time.Minute

func (k *retryKeys) get(to string, message object) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	for h, v := range k.m {
		if time.Since(v.at) > retryWindow {
			delete(k.m, h)
		}
	}
	h := fingerprint(to, message)
	if k.m[h].id == "" {
		if k.m == nil {
			k.m = map[[32]byte]retryKey{}
		}
		k.m[h] = retryKey{uuid(), time.Now()}
	}
	return k.m[h].id
}

func (k *retryKeys) forget(to string, message object) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m, fingerprint(to, message))
}

func fingerprint(to string, message object) [32]byte {
	b, _ := json.Marshal(message) // map keys come out sorted
	return sha256.Sum256(append([]byte(to+"\n"), b...))
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails since Go 1.24
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
