package sendgrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Message struct {
	ID      string `json:"sg_message_id"`
	To      string `json:"to_email"`
	From    string `json:"from_email"`
	Subject string `json:"subject"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Created string `json:"sg_message_id_created_at"`
}
type Window struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}
type Options struct {
	Window
	Domain, Query, Subuser string
	MaxMessages            int
}
type Meta struct {
	Safety     string   `json:"safety"`
	Source     string   `json:"source"`
	Window     Window   `json:"window"`
	Domain     string   `json:"domain,omitempty"`
	Query      string   `json:"query,omitempty"`
	Subuser    string   `json:"subuser,omitempty"`
	TimeField  string   `json:"time_field"`
	Requests   int      `json:"requests"`
	Scanned    int      `json:"scanned_messages"`
	Complete   bool     `json:"complete"`
	Unresolved []Window `json:"unresolved_windows"`
	Warnings   []string `json:"warnings"`
}

var domainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)

func NormalizeDomain(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s != "" && (!domainPattern.MatchString(s) || strings.Contains(s, "..") || len(s) > 253) {
		return "", Fail("invalid_input", 2, "domain must be a DNS name, such as dealhub.io")
	}
	return s, nil
}
func (o Options) Validate() error {
	if o.Since.IsZero() || !o.Since.Before(o.Until) || o.Since.Nanosecond() != 0 || o.Until.Nanosecond() != 0 {
		return Fail("invalid_input", 2, "since and until must be whole-second RFC3339 timestamps with since before until")
	}
	if o.MaxMessages < 1 || o.MaxMessages > 1000000 {
		return Fail("invalid_input", 2, "max-messages must be 1..1000000")
	}
	if len(o.Query) > 10000 {
		return Fail("invalid_input", 2, "query exceeds 10000 bytes")
	}
	if _, err := NormalizeDomain(o.Domain); err != nil {
		return err
	}
	return ValidateSubuser(o.Subuser)
}
func (c *Client) Search(ctx context.Context, o Options) ([]Message, Meta, error) {
	meta := Meta{Safety: "read", Source: "sendgrid_email_logs", Window: o.Window, Domain: o.Domain, Query: o.Query, Subuser: o.Subuser, TimeField: "sg_message_id_created_at", Complete: true, Unresolved: []Window{}, Warnings: []string{"Coverage is limited to retained, indexed logs; results are not an atomic snapshot. Recipient addresses are a proxy for users."}}
	if err := o.Validate(); err != nil {
		return nil, meta, err
	}
	pending := []Window{o.Window}
	seen := map[string]Message{}
	finish := func() ([]Message, Meta, error) {
		meta.Requests = c.requests
		meta.Scanned = len(seen)
		rows := make([]Message, 0, len(seen))
		for _, m := range seen {
			if matchesDomain(m.To, o.Domain) {
				rows = append(rows, m)
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
		return rows, meta, nil
	}
	for len(pending) > 0 {
		w := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		query := fmt.Sprintf(`sg_message_id_created_at >= TIMESTAMP %q AND sg_message_id_created_at < TIMESTAMP %q`, w.Since.UTC().Format(time.RFC3339), w.Until.UTC().Format(time.RFC3339))
		if o.Query != "" {
			query += " AND " + o.Query
		}
		body := map[string]any{"query": query, "limit": 1000}
		if o.Subuser != "" {
			body["subusers"] = []string{o.Subuser}
		}
		b, _ := json.Marshal(body)
		var page struct {
			Messages *[]Message `json:"messages"`
		}
		err := c.request(ctx, "POST", "/v3/logs", b, &page)
		if e, ok := err.(*Error); ok && e.Code == "request_budget" {
			meta.Complete = false
			meta.Unresolved = append(meta.Unresolved, w)
			meta.Unresolved = append(meta.Unresolved, pending...)
			meta.Warnings = append(meta.Warnings, e.Message)
			return finish()
		}
		if err != nil {
			return nil, meta, err
		}
		if page.Messages == nil {
			return nil, meta, Fail("response", 1, "SendGrid response is missing a messages array")
		}
		rows := *page.Messages
		if len(rows) > 1000 {
			return nil, meta, Fail("response", 1, "SendGrid exceeded requested result limit")
		}
		for _, m := range rows {
			t, err := time.Parse(time.RFC3339Nano, m.Created)
			if m.ID == "" || m.To == "" || err != nil || t.Before(w.Since) || !t.Before(w.Until) {
				return nil, meta, Fail("response", 1, "log row has missing identity or invalid/out-of-window creation timestamp")
			}
		}
		for _, m := range rows {
			if _, ok := seen[m.ID]; !ok && len(seen) >= o.MaxMessages {
				meta.Complete = false
				meta.Unresolved = append(meta.Unresolved, w)
				meta.Unresolved = append(meta.Unresolved, pending...)
				meta.Warnings = append(meta.Warnings, "message budget exhausted; narrow the range or raise --max-messages")
				return finish()
			}
			if old, ok := seen[m.ID]; ok && old != m {
				return nil, meta, Fail("response", 1, "conflicting rows for a message ID; retry against a stable time window")
			}
			seen[m.ID] = m
		}
		if len(rows) == 1000 && w.Until.Sub(w.Since) > time.Second {
			mid := w.Since.Add((w.Until.Sub(w.Since) / time.Second / 2) * time.Second)
			pending = append(pending, Window{mid, w.Until}, Window{w.Since, mid})
			continue
		}
		if len(rows) == 1000 {
			meta.Complete = false
			meta.Unresolved = append(meta.Unresolved, w)
			meta.Warnings = append(meta.Warnings, "a one-second window reached the API result cap")
		}
	}
	return finish()
}
func matchesDomain(email, domain string) bool {
	if domain == "" {
		return true
	}
	at := strings.LastIndexByte(email, '@')
	return at > 0 && strings.EqualFold(email[at+1:], domain)
}

type Counts struct {
	Messages int `json:"distinct_emails"`
	Users    int `json:"distinct_users"`
}
type Group struct {
	Key string `json:"key"`
	Counts
	Outcomes map[string]int `json:"outcomes"`
}
type Summary struct {
	Counts
	Outcomes map[string]Counts `json:"outcomes"`
	GroupBy  string            `json:"group_by"`
	Groups   []Group           `json:"groups"`
}

func Aggregate(rows []Message, groupBy string) (Summary, error) {
	s := Summary{Outcomes: map[string]Counts{}, GroupBy: groupBy, Groups: []Group{}}
	if groupBy != "recipient" && groupBy != "domain" && groupBy != "subject" && groupBy != "status" && groupBy != "day" {
		return s, Fail("invalid_input", 2, "group-by must be recipient, domain, subject, status, or day")
	}
	users := map[string]bool{}
	outcomeUsers := map[string]map[string]bool{}
	groupUsers := map[string]map[string]bool{}
	groups := map[string]*Group{}
	for _, m := range rows {
		if _, err := mail.ParseAddress(m.To); err != nil {
			return s, Fail("response", 1, "cannot count users: invalid recipient address in logs")
		}
		user := strings.ToLower(m.To)
		users[user] = true
		status := m.Status
		if status == "" {
			status = "unknown"
		}
		count := s.Outcomes[status]
		count.Messages++
		if outcomeUsers[status] == nil {
			outcomeUsers[status] = map[string]bool{}
		}
		outcomeUsers[status][user] = true
		count.Users = len(outcomeUsers[status])
		s.Outcomes[status] = count
		key := user
		switch groupBy {
		case "domain":
			key = user[strings.LastIndexByte(user, '@')+1:]
		case "subject":
			key = m.Subject
		case "status":
			key = status
		case "day":
			t, err := time.Parse(time.RFC3339Nano, m.Created)
			if err != nil {
				return s, err
			}
			key = t.UTC().Format("2006-01-02")
		}
		if groups[key] == nil {
			groups[key] = &Group{Key: key, Outcomes: map[string]int{}}
			groupUsers[key] = map[string]bool{}
		}
		g := groups[key]
		g.Messages++
		g.Outcomes[status]++
		groupUsers[key][user] = true
		g.Users = len(groupUsers[key])
	}
	s.Messages = len(rows)
	s.Users = len(users)
	for _, g := range groups {
		s.Groups = append(s.Groups, *g)
	}
	sort.Slice(s.Groups, func(i, j int) bool { return s.Groups[i].Key < s.Groups[j].Key })
	return s, nil
}
