package sendgrid

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fixtureClient(t *testing.T, budget int, f func(*http.Request) (int, string)) *Client {
	t.Helper()
	c, err := New("test-secret", "global", time.Second, budget, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.sendgrid.com" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("bad destination or auth")
		}
		code, body := f(r)
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	return c
}
func message(id, to, status string, sec int) Message {
	return Message{ID: id, To: to, Status: status, Created: fmt.Sprintf("2026-12-01T00:00:%02dZ", sec)}
}
func page(rows []Message) string {
	b, _ := json.Marshal(map[string]any{"messages": rows})
	return string(b)
}
func options() Options {
	start, _ := time.Parse(time.RFC3339, "2026-12-01T00:00:00Z")
	return Options{Window: Window{start, start.Add(2 * time.Second)}, Domain: "dealhub.io", MaxMessages: 10000}
}
func TestSplitAndAggregate(t *testing.T) {
	calls := 0
	c := fixtureClient(t, 10, func(r *http.Request) (int, string) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/v3/logs" {
			t.Fatal("unexpected operation")
		}
		var body struct {
			Query    string   `json:"query"`
			Limit    int      `json:"limit"`
			Subusers []string `json:"subusers"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Limit != 1000 || len(body.Subusers) != 1 || body.Subusers[0] != "123" {
			t.Fatalf("bad body: %+v", body)
		}
		if calls == 1 {
			rows := make([]Message, 1000)
			for i := range rows {
				rows[i] = message(fmt.Sprintf("noise-%d", i), "a@example.com", "delivered", i%2)
			}
			return 200, page(rows)
		}
		if calls == 2 {
			if !strings.Contains(body.Query, `< TIMESTAMP "2026-12-01T00:00:01Z"`) {
				t.Fatal(body.Query)
			}
			noise := []Message{}
			for i := 0; i < 1000; i += 2 {
				noise = append(noise, message(fmt.Sprintf("noise-%d", i), "a@example.com", "delivered", 0))
			}
			return 200, page(append(noise, []Message{message("a", "Alice@DEALHUB.IO", "delivered", 0), message("b", "alice@dealhub.io", "bounced", 0), message("a", "Alice@DEALHUB.IO", "delivered", 0), message("x", "x@dealhub.io.evil", "delivered", 0), message("y", "x@sub.dealhub.io", "delivered", 0)}...))
		}
		if !strings.Contains(body.Query, `>= TIMESTAMP "2026-12-01T00:00:01Z"`) {
			t.Fatal(body.Query)
		}
		noise := []Message{}
		for i := 1; i < 1000; i += 2 {
			noise = append(noise, message(fmt.Sprintf("noise-%d", i), "a@example.com", "delivered", 1))
		}
		return 200, page(append(noise, message("c", "bob@dealhub.io", "deferred", 1)))
	})
	o := options()
	o.Subuser = "123"
	rows, meta, err := c.Search(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || !meta.Complete || meta.Requests != 3 || meta.Scanned != 1005 {
		t.Fatalf("rows=%v meta=%+v", rows, meta)
	}
	sum, err := Aggregate(rows, "recipient")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Users != 2 || sum.Messages != 3 || len(sum.Groups) != 2 || sum.Outcomes["bounced"].Messages != 1 {
		t.Fatalf("%+v", sum)
	}
	if sum.Groups[0].Messages != 2 || sum.Groups[0].Outcomes["delivered"] != 1 {
		t.Fatalf("%+v", sum.Groups)
	}
}
func TestIncompleteCoverage(t *testing.T) {
	for _, tc := range []struct {
		name        string
		budget, max int
		seconds     int
		wantRows    int
	}{
		{"request budget", 1, 10000, 2, 1000}, {"saturated second", 3, 10000, 1, 1000}, {"message budget", 3, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixtureClient(t, tc.budget, func(*http.Request) (int, string) {
				rows := make([]Message, 1000)
				for i := range rows {
					rows[i] = message(fmt.Sprint(i), "a@dealhub.io", "delivered", 0)
				}
				return 200, page(rows)
			})
			o := options()
			o.Until = o.Since.Add(time.Duration(tc.seconds) * time.Second)
			o.MaxMessages = tc.max
			rows, meta, err := c.Search(context.Background(), o)
			if err != nil || meta.Complete || len(meta.Unresolved) == 0 || len(rows) != tc.wantRows {
				t.Fatalf("rows=%d meta=%+v err=%v", len(rows), meta, err)
			}
		})
	}
}
func TestRejectMalformedRows(t *testing.T) {
	for _, body := range []string{`{}`, `{"messages":null}`, `{"messages":[{}]}`, page([]Message{message("a", "a@dealhub.io", "delivered", 2)}), page([]Message{message("a", "a@dealhub.io", "delivered", 0), message("a", "b@dealhub.io", "delivered", 0)})} {
		c := fixtureClient(t, 2, func(*http.Request) (int, string) { return 200, body })
		if _, _, err := c.Search(context.Background(), options()); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}
func TestEmptyAndGrouping(t *testing.T) {
	c := fixtureClient(t, 2, func(*http.Request) (int, string) { return 200, `{"messages":[]}` })
	rows, meta, err := c.Search(context.Background(), options())
	if err != nil || !meta.Complete || rows == nil {
		t.Fatal(rows, meta, err)
	}
	for _, group := range []string{"recipient", "domain", "subject", "status", "day"} {
		sum, err := Aggregate([]Message{message("a", "a@dealhub.io", "", 0)}, group)
		if err != nil || sum.Outcomes["unknown"].Messages != 1 || len(sum.Groups) != 1 {
			t.Fatal(sum, err)
		}
	}
}
func TestReadOnlyBoundary(t *testing.T) {
	c := fixtureClient(t, 10, func(*http.Request) (int, string) { t.Fatal("unexpected network request"); return 200, `{}` })
	for _, op := range [][2]string{{"DELETE", "/v3/logs/a"}, {"POST", "/v3/mail/send"}, {"PATCH", "/v3/user"}, {"GET", "/v3/user"}} {
		if err := c.request(context.Background(), op[0], op[1], nil, new(any)); err == nil {
			t.Fatal(op)
		}
	}
	for _, id := range []string{"", "..", "../mail/send", "a?x=y", "a%2fb"} {
		if _, err := c.Detail(context.Background(), id, ""); err == nil {
			t.Fatal(id)
		}
	}
}
func TestDetailAndHTTPFailures(t *testing.T) {
	for _, tc := range []struct{ status, exit int }{{401, 3}, {403, 3}, {404, 4}, {400, 1}} {
		c := fixtureClient(t, 3, func(r *http.Request) (int, string) {
			if r.Method != "GET" || r.URL.Path != "/v3/logs/a.b" || r.URL.Query().Get("subuser") != "123" {
				t.Fatal(r.URL)
			}
			return tc.status, `{"secret":"test-secret"}`
		})
		_, err := c.Detail(context.Background(), "a.b", "123")
		e, ok := err.(*Error)
		if !ok || e.Exit != tc.exit || strings.Contains(e.Message, "test-secret") {
			t.Fatal(err)
		}
	}
	c := fixtureClient(t, 3, func(*http.Request) (int, string) { return 200, `{"events":[{"event":"bounce"}]}` })
	data, err := c.Detail(context.Background(), "a", "")
	if err != nil || !strings.Contains(string(data), "bounce") {
		t.Fatal(string(data), err)
	}
}
func TestResponseSizeAndCancellation(t *testing.T) {
	c := fixtureClient(t, 3, func(*http.Request) (int, string) { return 200, strings.Repeat(" ", 100) })
	c.maxBytes = 10
	if _, err := c.Detail(context.Background(), "a", ""); err == nil {
		t.Fatal("accepted oversized response")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := wait(ctx, time.Hour); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestRetryBudgetAndRedirect(t *testing.T) {
	calls := 0
	c := fixtureClient(t, 3, func(*http.Request) (int, string) {
		calls++
		if calls == 1 {
			return 429, `{}`
		}
		return 200, `{"events":[]}`
	})
	original := c.http.Transport
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		resp, err := original.RoundTrip(r)
		if err == nil {
			resp.Header.Set("Retry-After", "0")
		}
		return resp, err
	})
	if _, err := c.Detail(context.Background(), "a", ""); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	c = fixtureClient(t, 1, func(*http.Request) (int, string) { return 302, `{}` })
	original = c.http.Transport
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		resp, err := original.RoundTrip(r)
		resp.Header.Set("Location", "https://example.com/stolen")
		return resp, err
	})
	if _, err := c.Detail(context.Background(), "a", ""); err == nil {
		t.Fatal("followed redirect")
	}
}

func TestImmediateCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := wait(ctx, 0)
	e, ok := err.(*Error)
	if !ok || e.Exit != 5 {
		t.Fatal(err)
	}
}
