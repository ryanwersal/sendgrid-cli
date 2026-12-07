package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ryanwersal/sendgrid-cli/internal/output"
	"github.com/ryanwersal/sendgrid-cli/internal/sendgrid"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var Version = "dev"

type options struct {
	format, region    string
	compact           bool
	timeout, interval time.Duration
	maxRequests       int
}

func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	root := New(in, out)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var e *sendgrid.Error
	if !errors.As(err, &e) {
		e = &sendgrid.Error{Code: "invalid_input", Message: err.Error(), Exit: 2}
	}
	message := e.Message
	if token := os.Getenv("SENDGRID_API_KEY"); token != "" {
		message = strings.ReplaceAll(message, token, "[REDACTED]")
	}
	_ = output.Write(stderr, map[string]any{"schema_version": "1", "error": map[string]any{"code": e.Code, "message": message}}, "json", false)
	return e.Exit
}
func New(in io.Reader, out io.Writer) *cobra.Command {
	o := &options{}
	root := &cobra.Command{Use: "sg", Short: "Read-only SendGrid logs and recipient/outcome aggregation", Version: Version, SilenceErrors: true, SilenceUsage: true}
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(io.Discard)
	f := root.PersistentFlags()
	f.StringVar(&o.format, "output", "json", "Output format: json, yaml, table")
	f.BoolVar(&o.compact, "compact", false, "Compact JSON output")
	f.StringVar(&o.region, "region", "global", "API region: global or eu")
	f.DurationVar(&o.timeout, "timeout", 30*time.Second, "Timeout per HTTP request (maximum 5m)")
	f.DurationVar(&o.interval, "request-interval", time.Second, "Minimum spacing between requests")
	f.IntVar(&o.maxRequests, "max-requests", 100, "HTTP request budget, including retries (1..10000)")
	root.PersistentPreRunE = func(*cobra.Command, []string) error {
		if o.format != "json" && o.format != "yaml" && o.format != "table" {
			return sendgrid.Fail("invalid_input", 2, "output must be json, yaml, or table")
		}
		return nil
	}
	read := &cobra.Command{Use: "read", Short: "Read SendGrid data; no mutating operations"}
	logs := &cobra.Command{Use: "logs", Short: "Search retained logs and inspect message events"}
	root.AddCommand(read)
	read.AddCommand(logs)
	for _, name := range []string{"search", "aggregate"} {
		name := name
		var since, until, domain, query, subuser, groupBy string
		var maxMessages int
		var allowPartial bool
		cmd := &cobra.Command{Use: name, Short: map[string]string{"search": "Retrieve distinct messages in a bounded creation-time range", "aggregate": "Count distinct recipients, messages, and delivery outcomes"}[name], Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			start, err := time.Parse(time.RFC3339, since)
			if err != nil {
				return sendgrid.Fail("invalid_input", 2, "--since requires an RFC3339 timestamp")
			}
			end, err := time.Parse(time.RFC3339, until)
			if err != nil {
				return sendgrid.Fail("invalid_input", 2, "--until requires an RFC3339 timestamp")
			}
			d, err := sendgrid.NormalizeDomain(domain)
			if err != nil {
				return err
			}
			opts := sendgrid.Options{Window: sendgrid.Window{Since: start, Until: end}, Domain: d, Query: query, Subuser: subuser, MaxMessages: maxMessages}
			if err := opts.Validate(); err != nil {
				return err
			}
			if name == "aggregate" {
				if _, err := sendgrid.Aggregate(nil, groupBy); err != nil {
					return err
				}
			}
			client, err := o.client()
			if err != nil {
				return err
			}
			rows, meta, err := client.Search(cmd.Context(), opts)
			if err != nil {
				return err
			}
			if !meta.Complete && !allowPartial {
				return sendgrid.Fail("incomplete_results", 6, "cannot establish complete coverage: "+strings.Join(meta.Warnings[1:], "; ")+"; use --allow-partial to inspect explicitly incomplete results")
			}
			var data any = rows
			if name == "aggregate" {
				data, err = sendgrid.Aggregate(rows, groupBy)
				if err != nil {
					return err
				}
			}
			return o.render(cmd, data, meta)
		}}
		f := cmd.Flags()
		f.StringVar(&since, "since", "", "Inclusive message creation time, RFC3339 (required)")
		f.StringVar(&until, "until", "", "Exclusive message creation time, RFC3339 (required)")
		f.StringVar(&domain, "domain", "", "Exact recipient domain, case insensitive; excludes subdomains")
		f.StringVar(&query, "query", "", "Additional SendGrid Logs query conditions (joined with AND)")
		f.StringVar(&subuser, "subuser", "", "Numeric subuser ID when using a parent API key")
		f.IntVar(&maxMessages, "max-messages", 100000, "Maximum scanned messages before local domain filtering (1..1000000)")
		f.BoolVar(&allowPartial, "allow-partial", false, "Return incomplete results with meta.complete=false")
		if name == "aggregate" {
			f.StringVar(&groupBy, "group-by", "recipient", "Group by recipient, domain, subject, status, or day (UTC)")
		}
		_ = cmd.MarkFlagRequired("since")
		_ = cmd.MarkFlagRequired("until")
		logs.AddCommand(cmd)
	}
	var subuser string
	detail := &cobra.Command{Use: "get MESSAGE_ID", Short: "Read full event history for a message", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := o.client()
		if err != nil {
			return err
		}
		data, err := client.Detail(cmd.Context(), args[0], subuser)
		if err != nil {
			return err
		}
		return o.render(cmd, data, map[string]any{"safety": "read", "source": "sendgrid_email_logs"})
	}}
	detail.Flags().StringVar(&subuser, "subuser", "", "Numeric subuser ID when using a parent API key")
	logs.AddCommand(detail)
	agent := &cobra.Command{Use: "agent", Short: "Local command discovery"}
	agent.AddCommand(&cobra.Command{Use: "schema", Short: "Describe commands, flags, and aggregation semantics without credentials", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		commands := []any{}
		var visit func(*cobra.Command)
		visit = func(c *cobra.Command) {
			if c.RunE != nil || c.Run != nil {
				flags := []any{}
				addFlag := func(f *pflag.Flag) {
					required := len(f.Annotations[cobra.BashCompOneRequiredFlag]) > 0
					flags = append(flags, map[string]any{"name": f.Name, "type": f.Value.Type(), "default": f.DefValue, "description": f.Usage, "required": required})
				}
				c.LocalNonPersistentFlags().VisitAll(addFlag)
				c.InheritedFlags().VisitAll(addFlag)
				commands = append(commands, map[string]any{"command": c.CommandPath(), "usage": c.Use, "summary": c.Short, "flags": flags})
			}
			for _, child := range c.Commands() {
				visit(child)
			}
		}
		visit(root)
		return o.render(cmd, map[string]any{"name": "sg", "version": Version, "commands": commands, "configuration": []string{"SENDGRID_API_KEY"}, "read_only": true, "network_operations": []string{"POST /v3/logs (read-only search)", "GET /v3/logs/{sg_message_id}"}, "distinct_users": "case-insensitive recipient addresses, not application user IDs", "distinct_emails": "unique sg_message_id values", "outcomes": "current SendGrid message status; engagement events available with read logs get", "coverage": "since inclusive, until exclusive; retained/indexed logs only; non-atomic; incomplete results fail unless --allow-partial", "exit_codes": map[string]string{"0": "success", "1": "API/response/I/O error", "2": "invalid input/configuration", "3": "authentication/authorization", "4": "not found", "5": "rate limit/transport/cancellation", "6": "incomplete results"}}, map[string]any{"safety": "local"})
	}})
	root.AddCommand(agent)
	root.AddCommand(&cobra.Command{Use: "completions [bash|zsh|fish|powershell]", Short: "Generate shell completions locally", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		switch args[0] {
		case "bash":
			return root.GenBashCompletion(cmd.OutOrStdout())
		case "zsh":
			return root.GenZshCompletion(cmd.OutOrStdout())
		case "fish":
			return root.GenFishCompletion(cmd.OutOrStdout(), true)
		case "powershell":
			return root.GenPowerShellCompletion(cmd.OutOrStdout())
		}
		return fmt.Errorf("unsupported shell")
	}})
	var validateGroups func(*cobra.Command)
	validateGroups = func(c *cobra.Command) {
		if c.Run == nil && c.RunE == nil {
			c.Args = cobra.NoArgs
			c.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
		}
		for _, child := range c.Commands() {
			validateGroups(child)
		}
	}
	validateGroups(root)
	return root
}
func (o *options) client() (*sendgrid.Client, error) {
	return sendgrid.New(os.Getenv("SENDGRID_API_KEY"), o.region, o.timeout, o.maxRequests, o.interval)
}
func (o *options) render(cmd *cobra.Command, data, meta any) error {
	if err := output.Write(cmd.OutOrStdout(), output.Envelope(data, meta), o.format, o.compact); err != nil {
		return sendgrid.Fail("output", 1, err.Error())
	}
	return nil
}
