// Package update asks GitHub once a day whether a newer release exists.
package update

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	repoURL = "https://github.com/L480/plugkeeper"
	apiURL  = "https://api.github.com/repos/L480/plugkeeper/releases/latest"
)

var tagRe = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type Checker struct {
	Version string // the running version without "v"
	APIURL  string // for tests
	Every   time.Duration
	Client  *http.Client

	mu     sync.Mutex
	newer  string
	failed bool
}

func New(version string) *Checker {
	return &Checker{Version: version, APIURL: apiURL, Every: 24 * time.Hour, Client: &http.Client{Timeout: 10 * time.Second}}
}

// Enabled is false for builds that are no plain release, like "dev".
func (c *Checker) Enabled() bool { return parse(c.Version) != nil }

func parse(v string) []int {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	n := make([]int, 3)
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 || strconv.Itoa(x) != p {
			return nil
		}
		n[i] = x
	}
	return n
}

func newer(a, b []int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// Run checks at once and then every Every, until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	if !c.Enabled() {
		return
	}
	for {
		c.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.Every):
		}
	}
}

// Check asks once. A failure keeps the last result and is logged once until the next success.
func (c *Checker) Check(ctx context.Context) {
	tag, err := c.latest(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if !c.failed {
			log.Printf("update check: %v", err)
		}
		c.failed = true
		return
	}
	c.failed = false
	c.newer = ""
	if cur, got := parse(c.Version), parse(strings.TrimPrefix(tag, "v")); cur != nil && got != nil && newer(got, cur) {
		c.newer = strings.TrimPrefix(tag, "v")
	}
}

type badTag string

func (b badTag) Error() string { return "unexpected tag " + strconv.Quote(string(b)) }

func (c *Checker) latest(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "plugkeeper")
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := c.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", &statusError{res.StatusCode}
	}
	var body struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return "", err
	}
	if !tagRe.MatchString(body.Tag) {
		return "", badTag(body.Tag)
	}
	return body.Tag, nil
}

type statusError struct{ code int }

func (e *statusError) Error() string { return "GitHub answered " + strconv.Itoa(e.code) }

// Available returns the newer version and the address of its release page, or empty strings.
func (c *Checker) Available() (version, url string) {
	if c == nil {
		return "", ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.newer == "" {
		return "", ""
	}
	return c.newer, repoURL + "/releases/tag/v" + c.newer
}
