package sendgrid

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Error struct {
	Code    string
	Message string
	Exit    int
}

func (e *Error) Error() string                         { return e.Message }
func Fail(code string, exit int, message string) error { return &Error{code, message, exit} }

type Client struct {
	token, base string
	http        *http.Client
	maxBytes    int64
	requests    int
	maxRequests int
	interval    time.Duration
	last        time.Time
}

func New(token, region string, timeout time.Duration, maxRequests int, interval time.Duration) (*Client, error) {
	if strings.TrimSpace(token) == "" {
		return nil, Fail("configuration", 2, "set SENDGRID_API_KEY")
	}
	base := "https://api.sendgrid.com"
	if region == "eu" {
		base = "https://api.eu.sendgrid.com"
	} else if region != "global" {
		return nil, Fail("invalid_input", 2, "region must be global or eu")
	}
	if timeout <= 0 || timeout > 5*time.Minute || maxRequests < 1 || maxRequests > 10000 || interval < 0 {
		return nil, Fail("invalid_input", 2, "invalid timeout, request budget, or interval")
	}
	return &Client{token: token, base: base, maxBytes: 10 << 20, maxRequests: maxRequests, interval: interval, http: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("redirects are disabled") }}}, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, dest any) error {
	// Only the documented read-only search POST and individual log GET are allowed.
	if !(method == "POST" && path == "/v3/logs") && !(method == "GET" && strings.HasPrefix(path, "/v3/logs/")) {
		return Fail("read_only", 2, "operation is not allowed")
	}
	for attempt := 0; attempt < 3; attempt++ {
		if c.requests >= c.maxRequests {
			return Fail("request_budget", 6, "request budget exhausted; narrow the time range or raise --max-requests")
		}
		delay := time.Until(c.last.Add(c.interval))
		if err := wait(ctx, delay); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		c.requests++
		c.last = time.Now()
		resp, err := c.http.Do(req)
		if err != nil {
			return Fail("transport", 5, "SendGrid request failed (connection, timeout, cancellation, or redirect)")
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return Fail("response", 1, "could not read SendGrid response")
		}
		if int64(len(b)) > c.maxBytes {
			return Fail("response", 1, "SendGrid response exceeds 10 MiB")
		}
		if (resp.StatusCode == 429 || resp.StatusCode >= 500) && attempt < 2 {
			delay := time.Duration(1<<attempt) * time.Second
			if h := resp.Header.Get("Retry-After"); h != "" {
				if n, err := strconv.Atoi(h); err == nil {
					delay = time.Duration(n) * time.Second
				} else if t, err := http.ParseTime(h); err == nil {
					delay = time.Until(t)
				}
			}
			if delay > time.Minute {
				return Fail("rate_limit", 5, "SendGrid requested a retry delay over one minute; retry later")
			}
			if err := wait(ctx, delay); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode != 200 {
			exit := 1
			if resp.StatusCode == 401 || resp.StatusCode == 403 {
				exit = 3
			}
			if resp.StatusCode == 404 {
				exit = 4
			}
			if resp.StatusCode == 429 {
				exit = 5
			}
			return Fail("api_error", exit, fmt.Sprintf("SendGrid returned HTTP %d; check API key permissions, query, region, and log access", resp.StatusCode))
		}
		if err := json.Unmarshal(b, dest); err != nil {
			return Fail("response", 1, "SendGrid returned invalid JSON")
		}
		return nil
	}
	return Fail("api_error", 1, "request failed")
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		if ctx.Err() != nil {
			return Fail("cancelled", 5, "request cancelled")
		}
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return Fail("cancelled", 5, "request cancelled")
	case <-timer.C:
		return nil
	}
}

var subuserPattern = regexp.MustCompile(`^[0-9]+$`)

func ValidateSubuser(s string) error {
	if s != "" && !subuserPattern.MatchString(s) {
		return Fail("invalid_input", 2, "subuser must be a numeric ID")
	}
	return nil
}
func (c *Client) Detail(ctx context.Context, id, subuser string) (json.RawMessage, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\?#%\r\n") {
		return nil, Fail("invalid_input", 2, "invalid message ID")
	}
	if err := ValidateSubuser(subuser); err != nil {
		return nil, err
	}
	path := "/v3/logs/" + url.PathEscape(id)
	if subuser != "" {
		path += "?subuser=" + subuser
	}
	var data json.RawMessage
	err := c.request(ctx, "GET", path, nil, &data)
	return data, err
}
