# SendGrid CLI (`sg`)

Read-only SendGrid email investigation, inspired by the Shortcut CLI (`sc`): Go,
JSON by default, versioned response envelopes, structured errors, YAML/table
output, local agent discovery, shell completions, and bounded requests.

## Install with Homebrew

```sh
brew tap ryanwersal/tools
brew trust --cask ryanwersal/tools/sendgrid-cli
brew install --cask ryanwersal/tools/sendgrid-cli
sg --version
```

The cask installs `sg` and Bash, Zsh, and Fish completions on Apple Silicon and
Intel Macs running macOS 13 (Ventura) or later. Release binaries are ad-hoc signed
and are not Apple-notarized. The cask removes quarantine from the installed
executable only, following the other CLI casks in this tap.

## Build and configure

```sh
mise install
mise run check
mise run build
export PATH="$PWD/bin:$PATH"
export SENDGRID_API_KEY='...'
sg agent schema
```

The API key is read only from the environment. Use a key with permission to read
Email Logs. No credential file, token flag, configurable host, or redirects are
supported. `--region eu` selects SendGrid's EU API; the default is `global`.
When reading a subuser through a parent key, supply `--subuser NUMERIC_ID`.

## Answer a domain question

“How many distinct users and emails for dealhub.io, and what were their outcomes?”

```sh
sg read logs aggregate \
  --domain dealhub.io \
  --since 2026-12-01T00:00:00Z \
  --until 2026-12-07T00:00:00Z
```

Choose dates within your retained history. The response contains:

- `distinct_users`: distinct recipient addresses, compared case insensitively.
  These are a proxy for users; the CLI cannot map aliases or multiple addresses
  to application user IDs. It does not strip plus tags or dots.
- `distinct_emails`: unique `sg_message_id` values, not subjects or event counts.
- `outcomes`: distinct messages and recipients per current SendGrid status:
  delivered, bounced, blocked, dropped, deferred, processed, or unknown.
- `groups`: the same message breakdown for each recipient by default.

A recipient can appear in several outcome buckets, so their user counts do not
sum to the overall distinct user count. A delivered status does not prove the
message reached the inbox or was read. Use message details to inspect events and
failure reasons.

The domain match is exact and case insensitive. It includes `a@DEALHUB.IO`, but
excludes `a@sub.dealhub.io` and `a@dealhub.io.example`.

```sh
# Compare daily message outcomes, using UTC calendar days.
sg read logs aggregate --domain dealhub.io \
  --since 2026-12-01T00:00:00Z --until 2026-12-07T00:00:00Z \
  --group-by day

# Also supported: --group-by recipient, domain, subject, status.
sg read logs search --domain dealhub.io \
  --since 2026-12-01T00:00:00Z --until 2026-12-07T00:00:00Z

# Read the full event timeline for an ID from search results.
sg read logs get 'MESSAGE_ID'

# Narrow the upstream query using the SendGrid Logs query language.
sg read logs aggregate \
  --since 2026-12-01T00:00:00Z --until 2026-12-07T00:00:00Z \
  --query "status IN ('bounced', 'blocked')" --group-by domain

sg --output yaml read logs get 'MESSAGE_ID'
sg --compact agent schema
sg completions zsh
```

This is an agent-friendly command interface, not a built-in natural-language or
LLM service. An assistant can discover the commands, translate a question into
filters, and interpret structured results. No email data is sent to an LLM by
this program.

## Coverage and read-only guarantees

The CLI uses the newer [Email Logs API](https://www.twilio.com/docs/sendgrid/api-reference/email-logs),
which documents 30 days of retention. It does not use the older paid Email
Activity Feed API. It allows exactly two network operations:

- `POST /v3/logs`: read-only log search. POST here does not send mail or change data.
- `GET /v3/logs/{sg_message_id}`: read message details and events.

There are no write commands, generic HTTP commands, CSV export jobs, email sends,
or account changes. The client enforces the operation allowlist.

[Search](https://www.twilio.com/docs/sendgrid/api-reference/email-logs/filter-all-messages)
is limited to 1,000 messages and offers no pagination. The CLI splits saturated
time windows recursively, with inclusive lower and exclusive upper boundaries,
down to one second. Dates select **message creation time**
(`sg_message_id_created_at`), not the time of each delivery/open/click event.
Use whole-second RFC3339 timestamps with explicit time zones.

Recipient `LIKE` searches only support prefixes, so a domain query scans the
selected time range and filters the recipient domain locally. For busy accounts,
start with a short range or add selective `--query` conditions. The query is
appended with `AND`; use the documented Logs syntax (no nested expressions).

Defaults: 100 total HTTP attempts, 100,000 scanned unique messages, 1 second
between requests, 30 seconds per request, and 10 MiB per response. HTTP 429/5xx
responses retry up to twice within the same request budget. Retry-After delays
above one minute fail with a retry-later error. Tune `--max-requests`,
`--max-messages`, `--request-interval`, or `--timeout` as needed.

If any one-second window still hits the result cap, or a budget is exhausted,
the command exits **6** without emitting an apparently complete report. With
`--allow-partial`, it returns available results and `meta.complete: false`, plus
`unresolved_windows` and warnings. These counts are partial observations.
Messages observed in saturated parent windows are retained and deduplicated
against child results, including when a later request budget is exhausted.

`meta.complete: true` means every requested window returned below the result cap
and no CLI budget was exhausted. It does **not** establish historical coverage
outside SendGrid retention, account/subuser visibility, or indexing delays.
Results are not an atomic snapshot, and statuses can change while reading.
The CLI rejects missing identities/timestamps, out-of-window rows, and conflicting
rows for a message ID instead of silently guessing counts.

## Output and development

Successful JSON/YAML uses `{"schema_version":"1","data":...,"meta":...}`.
Table output shows data and coverage metadata; JSON is recommended for agents and
large reports. Errors are JSON on stderr; stdout contains only successful output.
Discovery and completions work without credentials or network access.

| Exit | Meaning |
| --- | --- |
| 0 | Success (possibly explicitly allowed partial results) |
| 1 | API, malformed response, or output failure |
| 2 | Invalid input or configuration |
| 3 | Authentication or authorization failure |
| 4 | Not found |
| 5 | Rate limit, transport failure, or cancellation |
| 6 | Incomplete results |

```sh
mise run check  # formatting, vet, race-enabled fixture tests
mise run build  # bin/sg
```

Tests use fake HTTP transports and do not require credentials or a SendGrid
account. No live-account validation is implied by passing the test suite.

## Releases

`VERSION` is the source of truth. Development builds report `dev`; release builds
embed the version in `sg --version` and `sg agent schema`.

1. Update `VERSION`, commit with jj, and push `main`.
2. Wait for CI to pass.
3. From an empty working-copy change directly above synchronized `main`, run
   `mise run release`.

The tag workflow verifies the version and main ancestry, runs tests and dependency
audits, builds both macOS architectures, and publishes archives, SHA-256 checksums,
and build provenance. It installs and audits the public release, then commits the
matching cask to `ryanwersal/homebrew-tools` using jj. The `release` environment's
`HOMEBREW_TAP_SSH_KEY` secret is a dedicated deploy key with write access only to
that tap. The workflow cannot modify SendGrid account data and needs no SendGrid
credentials.

Published assets are never overwritten. Rerun failed jobs after a partial failure.
To recover the tap update from published, checksum-verified archives:

```sh
gh workflow run release.yml --ref main -f tag=v0.1.0
```

Recovery installs and audits the published version before updating the tap, and
refuses to downgrade an existing cask. CI also checks Linux, macOS, and Windows,
release packaging, cask style, and cask audit. Dependabot maintains Go dependencies
and pinned GitHub Actions.

[Apache-2.0](LICENSE).
