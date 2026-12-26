# tailfix

Real-time SRE agent. Polls Loki for error bursts, reads the relevant source files from GitHub, asks an LLM to diagnose the root cause and propose a fix as small source edits, validates them, then opens a draft Pull Request.

```
Loki error burst → sanitize → detect → triage → analyse → remediate → validate → GitHub draft PR
```

> **Status:** ingest, detection, deduplication, fixes and the CI feedback loop are implemented — see [Roadmap](#roadmap). Generated fixes are proposals: PRs are always drafts and need human review.

---

## Features

| Feature | Details |
|---|---|
| **Lossless Loki ingest** | Polls `query_range` and pages through every range, so no entry is dropped however many arrive; re-reads a lookback window for late entries; supports `none`, `basic` (incl. Grafana Cloud) and `bearer` auth with an optional tenant |
| **Persistent cursor** | With `state.kind: postgres` the Loki position survives restarts, so errors logged while tailfix was down are still read; a second instance waits as a hot standby |
| **Multiline stack traces** | Traces shipped one line per Loki entry (Java/Kotlin, Python, Go, Node) are joined back into one event |
| **Level detection** | Error level from Loki labels, JSON, logfmt or plain text (`ERROR`, `err`, `fatal`, `SEVERE`, numeric pino/bunyan levels, …); a stack trace counts as an error even when logged at `INFO`/`WARN`; non-errors are ignored |
| **Structured logs** | For JSON and logfmt entries tailfix works with the message, error and stack trace inside them (logback/logstash, pino, winston, zap, slog, structlog, ECS, …), so distinct errors stay distinct and escaped traces are parsed |
| **Error signatures** | Every error gets a stable signature (service + error type + first frame in your code, line numbers ignored), so the same exception in two places is two errors and one error keeps its identity across restarts |
| **Per-signature detection** | One incident per distinct error once it reaches `min_occurrences` within `window` (default: the first occurrence), after gathering more events for `collect_for` |
| **PR deduplication** | GitHub is the source of truth: an open PR or issue for the signature means skip; after a merge or close the next occurrence opens a new PR that links to the previous one; the `tailfix:ignore` label silences an error |
| **Issues for non-code problems** | When the analysis concludes the error is not fixable in code (or no valid fix is found), tailfix opens a GitHub issue with the root cause and suggested action instead of a PR |
| **CI feedback loop** | tailfix watches GitHub CI on its own draft PRs: a failure it caused gets up to 3 follow-up commits, a failure it did not cause gets one re-run, and the outcome lands in the PR description or a comment. It stops the moment a human takes the PR out of draft or pushes to it |
| **Tests stay untouched** | Existing test code is never modified or deleted; tailfix may only add a test for the case it fixes, as whole new lines in an existing test file |
| **Readable branches** | Configurable per team: `bug/PAY-3f9a1c-nullpointer-findbyuser`; PR titles start with `[PAY-3f9a1c]` |
| **Concurrent ingest workers** | Each `targets:` entry with a `loki_query` gets its own goroutine + detector — multiple repos are monitored fully in parallel |
| **Bounded pipeline concurrency** | Up to 5 LLM+GitHub pipelines run simultaneously; a channel semaphore prevents unbounded goroutine growth |
| **Bounded cost** | At most `pipeline.max_runs_per_hour` incident runs (default 10) and 384 KB of source per prompt; a run that keeps failing is retried ever less often |
| **Graceful shutdown** | SIGTERM drains in-flight pipelines, each bounded by `pipeline.timeout` (default 15m), before the process exits |
| **Sensitive-data redaction** | Strips passwords, tokens, API keys, `Authorization` headers, URL credentials and private keys from log messages before detection |
| **Stacktrace parsing** | Java, Kotlin, TypeScript/JavaScript, Python and Go traces → error type and frames (JVM `Caused by` root cause first), mapped onto the repository tree by longest path-suffix match |
| **Code-aware fixes** | Fetches the source files from the stack trace and the files named by the analysis from GitHub and gives them to the LLM as context |
| **Three-stage LLM pipeline** | Triage → root-cause analysis → remediation, each as a focused prompt with its own output budget |
| **Structured LLM output** | All LLM calls use JSON Schema (`output_config.format`) — no brittle regex parsing; truncated responses (`max_tokens`) are detected and never used |
| **Edit-based patches** | The LLM returns search/replace edits (`old_text` → `new_text`) instead of whole files; each `old_text` must match exactly once |
| **Minimal LLM context** | The LLM receives the service name, the error pattern (first line of an error message, ≤ 120 chars, after redaction), a count summary, and source file contents — never raw log bodies |
| **Flow ID correlation** | Every pipeline run carries a `flow_id` through all log lines for end-to-end tracing |
| **Resilience stack** | Per-adapter retry, circuit breaker, rate limiter, and timeout via `failsafe-go`, on by default; only retryable errors (429, 5xx, timeouts, network) are retried |
| **Patch validation** | Before a PR is opened: edits must apply cleanly, touch only provided source files, and change something; Go files must still parse. Build and test checks belong to the target repo's CI |
| **Repair loop** | A rejected, truncated, or unparseable remediation is retried once with the diagnostics in the prompt (`pipeline.remediation_attempts`, default 2) |
| **Source-only edits** | Only `.java .kt .ts .tsx .js .jsx .py .go` files may be edited; dependency, build, CI, and config files and `.github/` are never touched |
| **Atomic, idempotent PRs** | All changed files land in one commit via the Git Data API on a deterministic branch per signature and attempt; a retry or restart reuses the branch and returns the existing PR |
| **Multi-repo routing** | One tailfix instance can monitor N services, each mapped to a different repo via the `targets:` config list; GitHub Enterprise via `scm.base_url` |
| **Docker Compose stack** | Loki + Promtail + Grafana + tailfix wired together; `docker compose up` starts everything |
| **Hexagonal architecture** | Ports & adapters — swap out Loki, the LLM, or GitHub without touching business logic |

---

## How it works

```mermaid
flowchart TD
    Loki["Loki\n(LogQL poll)"]
    Sanitize["Sanitize\n(redact secrets)"]
    Sign["Signature\n(stack trace → repo tree → hash)"]
    Detect["Detector\n(per signature)"]
    Dedup["Dedup\n(GitHub PRs/issues for the signature)"]
    Enrich["Enrich with Source\n(in-repo frames → FetchFile)"]
    Issue["GitHub issue\n(root cause + suggested action)"]
    Triage["LLM Triage\n(actionable? severity?)"]
    Skip["Skip\n(status line explains why)"]
    Analyse["LLM Root-Cause Analysis\n(root cause + affected files)"]
    Context["Editable context\n(stack-trace files + affected files,\nsource paths only)"]
    Remediate["LLM Remediation\n(search/replace edits)"]
    Validate["Patch validation\n(apply + allowlist + Go syntax)"]
    PR["GitHub\nDraft PR"]
    Terminal["Terminal status\n(detect → plan → fix → PR URL)"]

    Loki -->|log event| Sanitize
    Sanitize --> Sign
    Sign --> Detect
    Detect -->|incident fired| Dedup
    Dedup -->|open PR/issue or ignored| Skip
    Dedup -->|none, merged or closed| Enrich
    Enrich -->|source files attached| Triage
    Triage -->|not actionable| Issue
    Triage -->|actionable| Analyse
    Analyse --> Context
    Context -->|no editable source files| Issue
    Context --> Remediate
    Remediate -->|empty edits: fix is not in source| Issue
    Remediate --> Validate
    Validate -->|invalid / truncated: retry with diagnostics\nmax 2 attempts| Remediate
    Validate -->|attempts exhausted| Issue
    Validate -->|valid| PR
    PR --> Terminal
```

### Stage details

1. **Ingest** — Loki adapter polls `GET /loki/api/v1/query_range` every `poll_interval`, up to `now - delay`, and keeps requesting pages until a page comes back short, so bursts larger than `page_limit` are read completely. The cursor only advances after a whole range was read; a failed request is retried from the same cursor. Once a minute it also re-reads the last `lookback` window for entries that reached Loki late, dropping ones already seen. Stack-trace continuation lines are joined onto their header line per stream, the level is resolved (labels → JSON → logfmt → text, with the stack-trace override), the message, error and stack trace are taken out of JSON and logfmt entries, and each entry becomes a `domain.LogEvent`. Only error-level events continue. A `flow_id` is attached to the context at the start of each incident run so every downstream log line can be correlated.

2. **Sanitize** — Before the event enters the detector, `sanitizer.Redact` replaces sensitive values with `[REDACTED]`. See [Sensitive-data redaction](#sensitive-data-redaction) for the patterns.

3. **Sign** — The event is routed to its target repository (`targets:` or `scm.*`). The stack trace is parsed (error type + frames), each frame is resolved onto the repository's file list (fetched from GitHub, cached 10 min) by longest path-suffix match, and the signature is hashed from the service, the error type and the first in-repo frame's file and function — or, without a frame, from the first line with numbers, IDs, timestamps and addresses replaced by `<*>`. If the file list cannot be read, events are held and retried rather than signed differently.

4. **Detect, dedup and enrich** — The detector keeps a window per (repository, signature). When a signature reaches `detect.min_occurrences` within `detect.window`, tailfix waits `detect.collect_for` for more events, then checks GitHub (see [Deduplication](#deduplication)). If it proceeds, the in-repo files from the stack trace (up to 3) are fetched as context. `Incident.Pattern` (first line, ≤ 120 chars) and `Incident.Summary` are what the LLM sees of the logs — raw log bodies are never forwarded.

5. **Triage** — LLM prompt asks: *is this actionable, what is the severity?* Uses a JSON Schema contract so the response is always valid JSON `{"actionable": bool, "severity": "low|medium|high|critical", "summary": "..."}`. Non-actionable incidents end with a "Not a code fix" issue.

6. **Analyse** — LLM prompt includes severity, `Incident.Pattern`, `Incident.Summary`, and any fetched source files. Returns structured JSON `{"root_cause": "...", "affected_files": [...], "plan": "..."}`.

7. **Remediate** — The editable context is the enriched files plus any `affected_files` that exist in the repo, restricted to source files (see [Security](#security)). If there is nothing editable, a "Not a code fix" issue records the root cause and plan. The LLM returns `{"edits": [{"path", "old_text", "new_text"}], "pr_title", "pr_body"}`. An empty `edits` list means the fix is not a source change (e.g. a dependency version): instead of a PR, an issue records the root cause and plan for a human.

8. **Validate** — Edits are applied in order to the fetched content. A patch is rejected if any `old_text` is missing or ambiguous, a path is not an editable, provided source file, nothing changes, or a changed `.go` file no longer parses (`go/parser`). Rejected, truncated (`stop_reason: max_tokens`), or unparseable responses are sent back to the LLM with the diagnostics, up to `pipeline.remediation_attempts` (default 2) calls in total. When they are exhausted, a "No valid fix found" issue is opened.

9. **Open PR** — Right before opening, GitHub is checked again for the signature. The GitHub adapter creates one commit with all changed files via the Git Data API (tree → commit → ref) on the configured branch (e.g. `bug/TAILFIX-3f9a1c-nullpointer-userservice-getuser`, `-2`, `-3` for later attempts) and opens a draft pull request against `base_branch` titled `[TAILFIX-3f9a1c] …`, labelled `tailfix`, with a hidden `<!-- tailfix:signature=… -->` marker. The branch name is deterministic, so a run interrupted by a restart resumes: an open PR on that branch is reused (and missing labels are added), and a leftover branch without a PR is force-updated.

---

## Architecture

```mermaid
graph TD
    subgraph cmd
        CLI["cmd/tailfix\n(cobra CLI)"]
    end

    subgraph app["internal/app"]
        Wiring["app.go\n(concurrent workers\n+ routing table)"]
    end

    subgraph usecases["internal/usecases"]
        Detect["detect\n(sliding window)"]
        Pipeline["pipeline\n(triage → analyse → remediate)"]
        Prompts["prompts\n(minimal-context prompt builders)"]
    end

    subgraph resilience["internal/resilience"]
        Executor["Executor[T]\n(retry / CB / RL / timeout)"]
    end

    subgraph patchpkg["internal/patch"]
        PatchV["Validate\n(apply + allowlist + Go syntax)"]
    end

    subgraph adapters["internal/adapters"]
        LokiA["ingest/loki"]
        AnthropicA["llm/anthropic"]
        GithubA["scm/github"]
        StubA["stub (test)"]
    end

    subgraph ports["internal/ports"]
        LogSource["LogSource"]
        LLMProvider["LLMProvider"]
        PRTarget["PRTarget"]
        FileFetcher["FileFetcher"]
        SchemaFor["SchemaFor[T]()"]
    end

    subgraph domain["internal/domain"]
        LogEvent["LogEvent"]
        Incident["Incident\n(+Pattern, +Summary)"]
        SourceFile["SourceFile"]
        Patch["Patch\n(search/replace edits)"]
        ChangeSet["ChangeSet\n(final file contents)"]
    end

    subgraph support["internal/"]
        Sanitizer["sanitizer"]
        Stacktrace["stacktrace"]
        Config["config"]
        Obs["obs\n(logger + flow ID + status)"]
    end

    CLI --> Wiring
    Wiring --> Detect
    Wiring --> Pipeline
    Wiring --> Sanitizer
    Wiring --> Stacktrace
    Pipeline --> Prompts
    Pipeline --> PatchV
    AnthropicA --> Executor
    LokiA -.->|implements| LogSource
    AnthropicA -.->|implements| LLMProvider
    GithubA -.->|implements| PRTarget
    GithubA -.->|implements| FileFetcher
    StubA -.->|implements| LLMProvider
```

---

## Quick start

### Prerequisites

- Go 1.27.5+
- A running Loki instance (or use the Docker Compose stack below)
- An Anthropic API key
- A GitHub fine-grained personal access token for the target repos (permissions: see [Environment variables](#environment-variables))

### Build and run

```bash
git clone https://github.com/MarioCroSite/tailfix.git
cd tailfix

# build
make build

# copy and edit config
cp config.yaml my-config.yaml

# set secrets
export TAILFIX_ANTHROPIC_API_KEY=sk-ant-...
export TAILFIX_GITHUB_TOKEN=github_pat_...

./bin/tailfix run --config my-config.yaml
```

### Terminal output

```
INFO  tailfix started  ingest=loki llm=anthropic scm=github workers=3 max_pipelines=5
🔴 Error detected [3f9a1c]: java.lang.NullPointerException: user is null in api-gateway (12 occurrences)
📋 Plan: add null check before dereferencing optional in UserService.getUser
🔧 Working on fix...
✅ Done! Draft PR: https://github.com/myorg/api-gateway/pull/42
```

---

## Configuration

Full reference for `config.yaml`:

```yaml
# ── Ingest ────────────────────────────────────────────────────────────────────
ingest:
  kind: loki              # "loki" | "nop" (default: nop)
  url: http://localhost:3100
  query: '{app="my-service"}'   # level filtering happens inside tailfix
  poll_interval: 10s      # default: 5s
  delay: 2s               # query up to now-delay; Loki may accept entries late (default: 2s)
  lookback: 5m            # once a minute, re-read this window for late entries (default: 5m)
  max_catchup: 1h         # if the cursor lags further, skip ahead with a warning (default: 1h)
  page_limit: 1000        # entries per query_range page (default: 1000)
  auth:
    kind: none            # none | basic | bearer (default: none)
    # username: "123456"  # basic only; Grafana Cloud: instance ID
    # tenant: acme        # optional X-Scope-OrgID header
    # secret_env: MY_VAR  # env var holding the password/token
    #                     # (default: TAILFIX_LOKI_PASSWORD / TAILFIX_LOKI_TOKEN)

# ── State ─────────────────────────────────────────────────────────────────────
state:
  kind: memory            # memory | postgres (default: memory; postgres needs TAILFIX_DATABASE_URL)

# ── Detection (per error signature) ───────────────────────────────────────────
detect:
  window: 5m              # per-signature sliding window (default: 5m)
  min_occurrences: 1      # occurrences within window before tailfix reacts (default: 1)
  collect_for: 30s        # then gather more events of that error (default: 30s)

# ── LLM ───────────────────────────────────────────────────────────────────────
llm:
  kind: anthropic         # "anthropic" | "stub"
  model: claude-opus-5-5     # default
  base_url: ""            # default: https://api.anthropic.com
  timeout: 5m             # per LLM call, also the LLM per-attempt timeout (default: 5m)

# ── Pipeline ──────────────────────────────────────────────────────────────────
pipeline:
  timeout: 15m            # deadline for one incident run, also bounds shutdown drain (default: 15m)
  remediation_attempts: 2 # remediation calls per incident, >= 1 (default: 2)
  max_runs_per_hour: 10   # incident runs per hour across all services, 0 = unlimited (default: 10)

# ── CI feedback loop (GitHub Actions on tailfix's draft PRs) ──────────────────
ci:
  enabled: true           # default: true (needs scm.kind github)
  poll_interval: 1m       # how often each watched PR is checked (default: 1m)
  start_timeout: 30m      # no CI check by then → comment and stop (default: 30m)
  max_watch: 6h           # a watch never runs longer; raise it for slow CI (default: 6h)
  max_attempts: 3         # CI fix commits per PR (default: 3)

# ── Resilience (enabled by default; any field can be overridden) ──────────────
resilience:
  retry:
    enabled: true
    max_retries: 3        # default: 3
    initial_delay: 100ms  # default: 100ms
    max_delay: 2s         # default: 2s
    backoff_factor: 2     # default: 2
    jitter_factor: 0.2    # default: 0.2
  circuit_breaker:
    enabled: true
    failure_threshold: 5  # consecutive failures before opening (default: 5)
    success_threshold: 1  # successes needed to close again (default: 1)
    delay: 30s            # how long to stay open (default: 30s)
  rate_limiter:
    enabled: true
    max_executions: 60    # calls per period (default: 60)
    period: 1m            # default: 1m
    max_wait_time: 5s     # default: 5s
  timeout:
    enabled: true
    timeout: 30s          # per-attempt timeout for SCM calls (LLM uses llm.timeout) (default: 30s)

# ── Single-repo SCM (fallback / catch-all) ────────────────────────────────────
scm:
  kind: github            # "github" | "nop" (default: nop)
  owner: myorg            # user or organisation; required for github
  repo: my-service        # repository name; required for github
  base_branch: main
  base_url: ""            # default: https://api.github.com; set for GitHub Enterprise (applies to targets too, whose repo_url may then use that host)
  branch_template: "{prefix}/{team}-{signature}-{slug}"   # must contain {signature}
                          # variables: {prefix} {team} {signature} {slug} {service} {date}
  branch_prefix: bug      # default: bug
  team: TAILFIX           # ^[A-Z0-9-]+$, shown as [TEAM-3f9a1c] (default: TAILFIX)
  label: tailfix          # on every tailfix PR and issue (default: tailfix)
  ignore_label: tailfix:ignore   # put on any PR/issue of an error to silence it

# ── Multi-repo routing ────────────────────────────────────────────────────────
# Maps Loki service labels to individual repos.
# When a service matches an entry, that repo is used; otherwise scm.* is the fallback.
# loki_query: if set, a dedicated Loki reader goroutine is launched for this service.
# loki_url:   optional override; falls back to ingest.url.
targets:
  - service: spring-demo
    repo_url: https://github.com/myorg/spring-demo.git
    base_branch: main
    loki_query: '{service="spring-demo"}'  # dedicated reader
  - service: payments-api
    repo_url: https://github.com/myorg/payments-api.git
    base_branch: develop
    loki_url: http://loki-eu:3100                         # different Loki instance
    loki_query: '{service="payments-api"}'
    loki_auth:                                            # optional; inherits ingest.auth when omitted
      kind: bearer
      secret_env: EU_LOKI_TOKEN
    team: PAY                                             # overrides scm.team → bug/PAY-…
    # branch_prefix / branch_template / min_occurrences can be overridden the same way
```

`detect.min_events`, `detect.error_rate_threshold` and `detect.critical_burst_threshold` were removed in phase 9; configs that still set them fail at startup.

Unknown keys in `config.yaml` are rejected at startup, so typos and removed options fail loudly.

### Environment variables

| Variable | Required | Description |
|---|---|---|
| `TAILFIX_ANTHROPIC_API_KEY` | when `llm.kind: anthropic` | Anthropic API key |
| `TAILFIX_GITHUB_TOKEN` | when `scm.kind: github` or `targets:` is set | GitHub fine-grained token on the target repos with **Contents, Pull requests and Issues: read & write**, **Checks: read**, **Commit statuses: read** and **Actions: read & write** (the last three for the CI feedback loop; organisations may require admin approval) |
| `TAILFIX_LOKI_PASSWORD` | when a Loki auth block has `kind: basic` | Loki password (Grafana Cloud: an access-policy token); `secret_env` picks another variable name |
| `TAILFIX_LOKI_TOKEN` | when a Loki auth block has `kind: bearer` | Loki bearer token; `secret_env` picks another variable name |
| `TAILFIX_DATABASE_URL` | when `state.kind: postgres` | PostgreSQL connection URL, e.g. `postgres://tailfix:…@db:5432/tailfix?sslmode=require` |

#### Secrets from files (`_FILE`)

Every secret above can instead be read from a file: set `<NAME>_FILE` to the file's path (for example `TAILFIX_GITHUB_TOKEN_FILE=/run/secrets/github_token`). This is the convention used by the official Docker images (`POSTGRES_PASSWORD_FILE`, …) and lets Docker secrets, Kubernetes Secrets, or a Vault/Secrets Manager agent hand tailfix its credentials without putting them in the environment. One trailing newline is trimmed. Setting both `<NAME>` and `<NAME>_FILE` is a startup error. Secrets are never read from `config.yaml` and never logged.

```yaml
# docker-compose.yml
services:
  tailfix:
    environment:
      - TAILFIX_GITHUB_TOKEN_FILE=/run/secrets/github_token
    secrets: [github_token]
secrets:
  github_token:
    file: ./secrets/github_token.txt
```

```yaml
# Kubernetes container spec
env:
  - name: TAILFIX_GITHUB_TOKEN_FILE
    value: /etc/tailfix/github_token
volumeMounts:
  - { name: tailfix-secrets, mountPath: /etc/tailfix, readOnly: true }
# volumes: - { name: tailfix-secrets, secret: { secretName: tailfix } }
```

---

## State (PostgreSQL)

tailfix keeps its own state in a `ports.StateStore`. GitHub remains the source of truth for anything about PRs; the store holds only what tailfix produces itself.

- **What is stored:** the Loki cursor per source (`ingest_cursors`), the PR/issue numbers per signature (`signature_items`), failure backoffs (`signature_backoff`) and occurrence counts kept for 30 days (`signature_occurrences`), and one row per watched draft PR (`ci_watches`: branch, tailfix's last commit, attempts, state, attempt history; finished watches are kept 30 days). CI logs are never stored. Schema migrations are embedded in the binary and applied on startup.
- **`state.kind: memory`** (default) — nothing survives a restart; tailfix starts reading from "now" each time.
- **`state.kind: postgres`** — set `TAILFIX_DATABASE_URL` (or `_FILE`). After a restart tailfix resumes from the stored cursor (at most `ingest.max_catchup` back), so errors logged while it was down are still processed. If the database is unset or unreachable at startup, tailfix exits with an error; if a cursor write fails later, it keeps reading with the in-memory cursor and logs the error.
- **Multiple instances** — each Loki source is owned through a PostgreSQL advisory lock. A second instance with the same config waits and takes over when the first stops or loses its database connection.

### Ingest caveats

- **Exclude tailfix's own logs.** If tailfix's output reaches the Loki query, its own error lines become incidents. The shipped Compose config uses `{service=~".+", service!~"tailfix|loki|promtail|grafana|postgres"}`, which also keeps the demo infrastructure's own error logs out.
- **Very late entries.** Entries that reach Loki more than `ingest.lookback` after their timestamp (e.g. a log shipper buffering through a long outage) are not read. Entries stamped before the cursor tailfix started from are not re-read either, so a restart never re-emits already processed entries.
- **More than `page_limit` entries with the same nanosecond timestamp** cannot be paged through; tailfix logs a warning and skips the excess.

---

## Multi-repo setup

tailfix can monitor multiple services in a single instance. Each service is identified by the `service` label that Loki attaches to log streams.

```yaml
llm:
  kind: anthropic

# scm.* is the catch-all — incidents from services not listed in targets: land here
scm:
  kind: github
  owner: myorg
  repo: monorepo
  base_branch: main

targets:
  - service: spring-demo
    repo_url: https://github.com/myorg/spring-demo.git
    base_branch: main
    loki_query: '{service="spring-demo"}'
  - service: payments-ts
    repo_url: https://github.com/myorg/payments-ts.git
    base_branch: develop
    loki_query: '{service="payments-ts"}'
```

Routing logic:
1. If the incident's service matches a `targets:` entry → use that repo.
2. Otherwise → fall back to `scm.*`.

Concurrency model:
- The default `ingest:` stream is always read by one goroutine + detector.
- Each `targets:` entry with a `loki_query` gets its own dedicated goroutine + detector, so events from different services never block each other.
- All pipeline goroutines share a single semaphore (max 5 concurrent LLM+GitHub runs).

---

## Stacktrace parsing

The parser returns the error type and the frames (function, file, line) of a trace; the frames are then resolved onto the repository's file list by **longest path-suffix match**.

| Language | Frame example | Error type | Resolved (example repo) |
|---|---|---|---|
| Java | `at com.acme.user.UserService.findByUser(UserService.java:42)` | `NullPointerException` (root `Caused by` wins) | `services/user/src/main/java/com/acme/user/UserService.java` |
| Kotlin | `at com.acme.orders.OrderRepo.save(OrderRepo.kt:12)` | `IllegalStateException` | `src/main/kotlin/com/acme/orders/OrderRepo.kt` |
| TypeScript / Node | `at addItem (/app/src/cart.ts:12:5)` | `TypeError` | `src/cart.ts` |
| Python | `File "/app/billing/charge.py", line 31, in charge` | `KeyError` | `billing/charge.py` |
| Go (crashes, panics recovered by `net/http` or logged with `debug.Stack()`, zap stacks) | `main.(*Handler).ServeHTTP(...)` + `/app/internal/http/handler.go:42` | `nil pointer dereference` | `internal/http/handler.go` |

Frames under `node_modules`, `vendor`, `site-packages`, `.venv`, `/usr/local/go/` and similar are never "your code". A path that matches two repository files equally well is skipped. For repositories too large for one tree listing (GitHub truncates it), a path heuristic is used instead.

---

## CI feedback loop

When tailfix opens a draft PR it starts a **watch** and checks the PR about once a minute (GitHub API only, with `ETag` requests that do not count against the rate limit):

```
watching ──(all checks green)──────────────► passed      PR description gains "## CI fixes by tailfix"
   ├──(no check within 30 min)──────────────► gave_up    comment: CI did not start (workflows that skip drafts)
   ├──(not draft / closed / merged / human push)──► stopped (nothing written)
   ├──(failure not caused by tailfix)
   │      ├─ first time for this commit → re-run the failed jobs
   │      └─ again                      → gave_up (comment)
   └──(failure caused by tailfix)
          ├─ fewer than 3 fixes → read the job log, fix, push "fix(ci): tailfix attempt n/3 — …"
          └─ 3 fixes used       → gave_up (comment: what failed, what was tried, what is left)
```

- **Is it tailfix's fault?** A check that also fails on the base branch, a cancelled/timed-out job or an infrastructure signal in the log (runner lost, network/registry timeout, disk full, OOM) is not; everything else is classified by the LLM from the log excerpt and the PR diff. When an existing test fails because it asserts the old behaviour, tailfix does not touch it — the comment names the test for a human.
- **Both check runs and legacy commit statuses** count; tailfix never declares success while any check is red or a workflow run is unfinished (jobs waiting for others through `needs:` are not listed as checks yet).
- **Repeated failures do not run up costs.** When a check of the PR fails after the LLM was asked (unusable answer, timeout, rejected push), the wait before the next try doubles, and after 5 failures in a row tailfix comments and stops. LLM and GitHub outages do not count.
- **CI that takes longer** than ~30 minutes per run may need a larger `ci.max_watch` (worst case ≈ first run + re-run + 3 × (fix run + re-run)).

---

## Deduplication

tailfix keeps no list of "known errors" of its own: every PR and issue it opens carries the `tailfix` label and a hidden `<!-- tailfix:signature=<16 hex> -->` marker, and the state store remembers the item numbers per signature. Before acting on an error, tailfix looks at that signature's items on GitHub:

| Latest item for the signature | The error occurs again → tailfix |
|---|---|
| none | opens a PR (or an issue when it is not a code fix) |
| open PR or open issue | skips — no LLM call |
| merged PR | opens a new PR at once, branch suffix `-2`, `-3`, …, body starting "This error (TEAM-3f9a1c) occurred again after #42 was merged." |
| PR closed without merging | the same — the error is still there, so a human should see it again |
| closed issue | analyses again |
| any item labelled `tailfix:ignore` | skips for good, until the label is removed |

- Skips are cached for 5 minutes, so a flood of one error costs one GitHub lookup per 5 minutes.
- A failed run does not open an issue; the signature backs off for 1 hour, doubling with every further failure up to 24 hours, because each retry pays for the same analysis. Outages do not make the wait grow, and when the LLM was unavailable before anything was spent the retry comes after 5 minutes. To retry at once after fixing e.g. a token permission, restart tailfix; with `state.kind: postgres` the wait survives a restart, so also delete the rows in `signature_backoff` first.
- Once `pipeline.max_runs_per_hour` is reached, further errors are skipped with a warning and handled when they occur again after a run becomes free. The limit is counted in memory, per tailfix process.
- With PostgreSQL, two tailfix instances never handle the same signature at once (advisory lock).
- **Known limitation:** if someone removes the `tailfix` label from a PR *and* the state store has no record of it (e.g. `state.kind: memory` after a restart), tailfix no longer sees that PR.

---

## Sensitive-data redaction

All log messages are scrubbed before detection, so the error pattern sent to the LLM is already redacted. Patterns matched (case-insensitive):

| Pattern | Example input | Redacted output |
|---|---|---|
| `key=value` | `password=hunter2` | `password=[REDACTED]` |
| `"key": "value"` (JSON) | `{"token": "abc123"}` | `{"token": "[REDACTED]"}` |
| `key: value` (YAML / structured log) | `api_key: sk-abc` | `api_key: [REDACTED]` |
| Authorization header | `Authorization: Bearer eyJ...` | `Authorization: Bearer [REDACTED]` |
| URL credentials | `postgres://app:hunter2@db/x` | `postgres://app:[REDACTED]@db/x` |
| Known tokens anywhere | `ghp_…`, `github_pat_…`, `sk-…`, `AKIA…`, `xoxb-…`, JWTs, PEM private keys | `[REDACTED]` |

Covered keys: `password`, `passwd`, `pwd`, `token`, `api_key`, `apikey`, `secret`, `credential(s)`, `passphrase`, `private_key`, `access_key`, `secret_key`, each also with a prefix (`DB_PASSWORD`, `client_secret`, `accessToken`) and in hyphenated or camelCase form. Redaction is pattern-based: a secret logged without a telling key or format is not recognised.

### What is sent to the LLM

- the service name,
- `Incident.Pattern` — first line of the most recent error-level message, ≤ 120 chars, after redaction,
- `Incident.Summary` — e.g. `"12 occurrences of NullPointerException in api-gateway"`,
- the error type, occurrence count and event count,
- **the contents of source files** fetched from the repository (stack-trace files and files named by the analysis).

Files over 128 KB are left out, and one prompt carries at most 384 KB of source.

Raw log bodies and stack traces are not sent to the LLM; stack traces are only parsed locally to find file paths. When tailfix opens a GitHub **issue**, it quotes up to 3 redacted sample events in it.

For the CI feedback loop the LLM additionally receives the PR's diff, the files involved read from the PR branch, and an **excerpt of the failed job's log** (ANSI codes and timestamps stripped, at most 300 lines / 32 KB around the first failure, redacted like Loki messages). Polling CI never calls the LLM.

---

## Security

The LLM proposes edits; Go code decides what reaches GitHub. The model has no tools and cannot open PRs, delete branches, or touch other repositories.

- **Source files only** — edits are accepted only for `.java`, `.kt`, `.ts`, `.tsx`, `.js`, `.jsx`, `.py`, `.go`. Dependency, build, CI, and configuration files (`pom.xml`, `build.gradle(.kts)`, `package.json`, lockfiles, `go.mod`, `Dockerfile`, `Makefile`, `Jenkinsfile`, …) are never edited. tailfix fixes the current code; it does not add libraries or change project configuration.
- **Forbidden paths** — `.github/**`, `.git/**`, absolute paths, and any path containing `..` are always rejected.
- **No new files** — every edit must target an existing file that was given to the model as context.
- **Draft PRs** — every PR is a draft and needs human review before merging.
- **Existing tests are never changed** — in a test file (`src/test/`, `*Test.java`, `*.spec.ts`, `test_*.py`, `*_test.go`, …) an edit may only insert whole new lines before or after existing code, and never `@Disabled`, `.skip(`, `t.Skip`, `pytest.mark.skip` and similar. Commenting out, wrapping or editing an assertion is rejected.
- **Nobody is notified by accident** — `@Transactional` and similar words in generated text are published so that GitHub does not treat them as mentions.
- **Hands off once a human steps in** — CI follow-up commits are pushed without force and only while the PR is a draft whose head is tailfix's own last commit.

---

## Resilience

Every LLM and SCM adapter is wrapped in a `resilience.Executor[T]` built once at startup. Resilience is enabled by default (`resilience.DefaultConfig()`); YAML overrides individual fields. Policies, outermost first:

1. **Rate limiter** — smooth limiter, `max_executions` per `period`, waiting at most `max_wait_time`.
2. **Circuit breaker** — opens after `failure_threshold` consecutive failures; closes after `success_threshold` successes; stays open for `delay`.
3. **Retry** — up to `max_retries` retries with exponential back-off between `initial_delay` and `max_delay`. Only retryable errors are retried: HTTP 429, 5xx (including Anthropic's 529 overloaded), per-attempt timeouts (not for LLM calls, which are long and may have been billed), and network errors. 4xx errors (e.g. a 403 from a token without write access), decode errors, and truncated LLM output fail immediately.
4. **Timeout** — per attempt: `resilience.timeout.timeout` for SCM calls, `llm.timeout` for LLM calls.

Because CB and RL are stateful, the executor is constructed once (not per call), so failure counts and token buckets accumulate correctly across requests.

---

## Docker Compose stack

The included `docker-compose.yml` starts a full local observability stack:

```
┌──────────────────────────────────────────────────┐
│  Docker host                                      │
│                                                   │
│  ┌──────────┐   push logs   ┌─────────────────┐  │
│  │ Promtail │ ────────────▶ │   Loki :3100    │  │
│  │ (Docker  │               └────────┬────────┘  │
│  │  socket) │                        │ poll       │
│  └──────────┘               ┌────────▼────────┐  │
│                              │    tailfix      │  │
│  ┌──────────┐  query Loki   │  (this agent)   │  │
│  │ Grafana  │ ◀────────────  └────────┬────────┘  │
│  │  :3000   │                 cursor  │           │
│  └──────────┘               ┌────────▼────────┐  │
│                              │ Postgres :5432  │  │
│                              └─────────────────┘  │
└──────────────────────────────────────────────────┘
```

```bash
# 1. Copy and fill in API keys
cp .env.example .env
# edit .env: TAILFIX_ANTHROPIC_API_KEY + TAILFIX_GITHUB_TOKEN + TAILFIX_POSTGRES_PASSWORD

# 2. Start the stack
docker compose up --build -d

# 3. Open Grafana
open http://localhost:3000   # Loki is pre-configured as a datasource

# 4. Tear down
docker compose down -v
```

Loki, Grafana (anonymous admin) and PostgreSQL are published on `127.0.0.1` only, and tailfix runs as an unprivileged user (uid 10001), so the mounted `config.yaml` and any `_FILE` secrets must be readable by that user.

The `tailfix` service has `stop_grace_period: 2m`, so a PR being opened when you run `docker compose stop` can finish (Docker's default is 10 s).

The `postgres` service stores tailfix's state (named volume `postgres-data`); its password comes from `TAILFIX_POSTGRES_PASSWORD` in `.env` (default `tailfix` for local use only), and `docker-compose.yml` builds `TAILFIX_DATABASE_URL` from it.

Promtail uses Docker service discovery — it automatically scrapes stdout/stderr from all containers on the Docker socket and ships them to Loki tagged with the `service` label.

To use real providers, edit `docker/tailfix/config.yaml` and change `llm.kind: stub → anthropic` and `scm.kind: nop → github`. With the default `stub` + `nop` setup there are no source files to edit, so detected incidents end with a "no editable source files" skip line — that is expected.

---

## Development

```bash
make build    # compile to bin/tailfix
make test     # go test ./...
make test-integration  # starts Compose postgres and runs the PostgreSQL state-store tests
make vet      # go vet ./...
make lint     # golangci-lint run ./...
make cover    # test + coverage gate (≥ 80%)
make run      # go run ./cmd/tailfix run --config config.yaml
```

CI (`.github/workflows/ci.yml`) runs formatting, vet, build, all tests including the PostgreSQL ones, the coverage gate, the race detector and a vulnerability scan and an image build on every pull request.

### Adding a new LLM provider

1. Implement `ports.LLMProvider`:
   ```go
   type LLMProvider interface {
       Complete(ctx context.Context, req LLMRequest) (LLMResponse, error)
   }
   ```
   `LLMRequest.Schema` carries the JSON Schema for the expected response (generated by `ports.SchemaFor[T]()`). When non-nil, your provider should request structured output from the upstream API.
2. Add a case to the `switch cfg.LLM.Kind` block in `internal/app/app.go`.
3. Wrap the adapter in `resilience.NewExecutor[ports.LLMResponse](cfg.Resilience)` using the `WithResilience` option on your adapter struct.
4. Honour `LLMRequest.MaxTokens`, return `ports.ErrOutputTruncated` when the model hit its output limit, and return `*resilience.HTTPError` for non-success statuses so retries classify correctly.

### Adding a new log source

1. Implement `ports.LogSource`:
   ```go
   type LogSource interface {
       Events(ctx context.Context) (<-chan domain.LogEvent, error)
   }
   ```
2. Add a case to the `switch cfg.Ingest.Kind` block in `internal/app/app.go`.

### Adding a new SCM adapter

1. Implement `ports.PRTarget`:
   ```go
   type PRTarget interface {
       OpenDraftPR(ctx context.Context, cs domain.ChangeSet) (string, error)
   }
   ```
   `ChangeSet.Files` holds the full new content of each changed file. Make the call idempotent — a retry must not open a second PR.
2. Implement `ports.FileFetcher` (wrap `ports.ErrFileNotFound` for missing files) so the pipeline can read source files.
3. Add a case to the `switch cfg.SCM.Kind` block in `internal/app/app.go`.

---

## Project layout

```
tailfix/
├── cmd/tailfix/             # CLI entry point (cobra)
├── internal/
│   ├── adapters/
│   │   ├── ingest/loki/     # Loki log-stream adapter
│   │   ├── llm/anthropic/   # Anthropic Claude adapter (JSON Schema structured output)
│   │   ├── scm/github/      # GitHub PR adapter + FileFetcher
│   │   └── stub/            # In-memory stub for tests
│   ├── app/                 # Wiring: load config, wire adapters, run concurrent workers
│   ├── config/              # YAML config loading + ParseRepoURL
│   ├── domain/              # Pure value types (LogEvent, Incident, Patch, FileEdit, ChangeSet, SourceFile)
│   ├── obs/                 # Structured logger, flow ID helpers, terminal status printer
│   ├── patch/               # Apply + validate LLM edits, source-only path policy
│   ├── ports/               # Interfaces + SchemaFor[T]() + LLMResponse.Decode()
│   ├── resilience/          # Executor[T]: retry / circuit breaker / rate limiter / timeout
│   ├── sanitizer/           # Sensitive-data redaction
│   ├── stacktrace/          # Multi-language stack frame parser
│   └── usecases/
│       ├── detect/          # Sliding-window burst detector (populates Pattern + Summary)
│       └── pipeline/        # Triage → analyse → remediate (+ repair loop) pipeline
├── docker/                  # Loki, Promtail, Grafana, tailfix config files
├── Dockerfile               # Multi-stage build (golang:1.27.5-alpine → alpine:3.23)
└── docker-compose.yml       # Full local stack
```

---

## Roadmap

- **Phase 8 — reliable ingest (delivered):** paginated, lossless Loki polling with lookback for late entries, Loki auth (`none` / `basic` / `bearer`, tenant), multiline stack-trace reassembly, format-agnostic level detection, PostgreSQL state store with a persistent cursor and standby instances, and `_FILE` secrets.
- **Phase 9 — error signatures and PR dedup (delivered):** stack-trace parsing for Java, Kotlin, TypeScript, Python and Go mapped onto the repository tree; error signatures; per-signature detection; GitHub-based dedup with `tailfix:ignore`; issues when an error is not fixable in code; configurable branch names; restart-safe PR creation.
- **Phase 10 — CI feedback loop (delivered):** watch GitHub CI on draft PRs, fix failures tailfix caused (≤ 3 commits, existing tests untouched), re-run once for failures it did not cause, report in the description or a comment.
- **Next:** webhooks instead of polling (faster reaction, fewer API calls), CI systems beyond GitHub Actions, a GitHub App identity (`tailfix[bot]`).
