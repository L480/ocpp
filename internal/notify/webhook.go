package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// Sign is the value of X-Plugkeeper-Signature: HMAC-SHA256 over timestamp + "." + body.
func Sign(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// errorClass names a failure without the URL, which may carry a token.
func errorClass(err error) string {
	var dns *net.DNSError
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &dns):
		return "dns lookup failed"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &ne):
		return "connection failed"
	}
	return "request failed"
}

func (s *Service) sendWebhook(ctx context.Context, d store.Delivery) store.Result {
	if d.ChannelID == nil {
		return store.Result{Outcome: "failed", Err: "channel was removed"}
	}
	c, err := s.St.GetChannel(ctx, *d.ChannelID)
	if err != nil {
		return store.Result{Outcome: "failed", Err: "channel was removed"}
	}
	body := []byte(d.Body)
	req, err := http.NewRequestWithContext(ctx, "POST", c.Config.URL, bytes.NewReader(body))
	if err != nil {
		return store.Result{Outcome: "failed", Err: "invalid URL"}
	}
	for k, v := range c.Config.Headers {
		req.Header.Set(k, v)
	}
	stamp := strconv.FormatInt(s.Now().Unix(), 10)
	req.Header.Set("Content-Type", d.ContentType)
	req.Header.Set("User-Agent", "plugkeeper")
	req.Header.Set("X-Plugkeeper-Event", d.EventType)
	req.Header.Set("X-Plugkeeper-Delivery", d.ExtID)
	req.Header.Set("X-Plugkeeper-Timestamp", stamp)
	if c.Config.Secret != "" {
		req.Header.Set("X-Plugkeeper-Signature", Sign(c.Config.Secret, stamp, body))
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return store.Result{Outcome: "retry", Err: errorClass(err), Retry: s.retryAt(d.Attempts)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // the answer is never stored
	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return store.Result{Outcome: "sent", Status: code}
	case code == 408 || code == 429 || code >= 500:
		at := s.retryAt(d.Attempts)
		if w := retryAfter(resp.Header.Get("Retry-After"), s.Now()); w > 0 {
			if left := d.CreatedAt.Add(store.DeliveryLife).Sub(s.Now()); w > left { // it would expire before the receiver is ready
				return store.Result{Outcome: "failed", Err: "HTTP " + strconv.Itoa(code) + ", asked to wait " + w.Round(time.Second).String() + ", longer than the delivery lives", Status: code}
			}
			if t := s.Now().Add(w); t.After(at) {
				at = t
			}
		}
		return store.Result{Outcome: "retry", Err: "HTTP " + strconv.Itoa(code), Status: code, Retry: at}
	}
	return store.Result{Outcome: "failed", Err: "HTTP " + strconv.Itoa(code), Status: code}
}

// retryAfter reads seconds or an HTTP date; 0 if it is neither or already past.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
