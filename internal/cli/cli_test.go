package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLocalDiscoveryAndRejections(t *testing.T) {
	t.Setenv("SENDGRID_API_KEY", "")
	for _, tc := range []struct {
		args []string
		exit int
	}{
		{[]string{"agent", "schema"}, 0},
		{[]string{"--version"}, 0},
		{[]string{"completions", "zsh"}, 0},
		{[]string{"write", "send"}, 2},
		{[]string{"read", "logs", "serach"}, 2},
		{[]string{"read", "logs", "aggregate"}, 2},
		{[]string{"read", "logs", "aggregate", "--since", "bad", "--until", "bad"}, 2},
		{[]string{"read", "logs", "aggregate", "--since", "2026-12-01T00:00:00Z", "--until", "2026-12-02T00:00:00Z"}, 2},
		{[]string{"--output", "xml", "agent", "schema"}, 2},
	} {
		var out, stderr bytes.Buffer
		exit := Run(context.Background(), tc.args, strings.NewReader(""), &out, &stderr)
		if exit != tc.exit {
			t.Fatalf("%v exit=%d err=%s", tc.args, exit, stderr.String())
		}
		if exit != 0 && (out.Len() != 0 || !json.Valid(stderr.Bytes())) {
			t.Fatalf("bad error output: %s %s", out.String(), stderr.String())
		}
	}
}
func TestSchemaDocumentsSafetyAndRequiredInputs(t *testing.T) {
	var out, stderr bytes.Buffer
	if Run(context.Background(), []string{"--compact", "agent", "schema"}, nil, &out, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	for _, want := range []string{`"read_only":true`, `"command":"sg read logs aggregate"`, `"name":"since"`, `"required":true`, `"distinct_emails"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want)
		}
	}
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAggregationCommandAndPartialPolicy(t *testing.T) {
	t.Setenv("SENDGRID_API_KEY", "test-key")
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://api.sendgrid.com/v3/logs" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[{"sg_message_id":"a","to_email":"a@dealhub.io","status":"delivered","sg_message_id_created_at":"2026-12-01T00:00:00Z"},{"sg_message_id":"b","to_email":"a@dealhub.io","status":"bounced","sg_message_id_created_at":"2026-12-01T00:00:00Z"}]}`)), Request: r}, nil
	})
	base := []string{"read", "logs", "aggregate", "--domain", "dealhub.io", "--since", "2026-12-01T00:00:00Z", "--until", "2026-12-02T00:00:00Z"}
	for _, tc := range []struct {
		flags    []string
		exit     int
		complete bool
		emails   int
	}{
		{nil, 0, true, 2},
		{[]string{"--max-messages", "1"}, 6, false, 0},
		{[]string{"--max-messages", "1", "--allow-partial"}, 0, false, 1},
	} {
		var out, stderr bytes.Buffer
		args := append(append([]string{}, base...), tc.flags...)
		code := Run(context.Background(), args, nil, &out, &stderr)
		if code != tc.exit {
			t.Fatal(code, stderr.String())
		}
		if code != 0 {
			if out.Len() != 0 || !json.Valid(stderr.Bytes()) {
				t.Fatal(out.String(), stderr.String())
			}
			continue
		}
		var result struct {
			Data struct {
				Users  int `json:"distinct_users"`
				Emails int `json:"distinct_emails"`
			} `json:"data"`
			Meta struct {
				Complete bool `json:"complete"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Data.Users != 1 || result.Data.Emails != tc.emails || result.Meta.Complete != tc.complete {
			t.Fatal(out.String())
		}
	}
}
