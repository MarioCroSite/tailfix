# tailfix

Real-time SRE agent. Polls Loki for error bursts, reads the relevant source files from GitHub, asks an LLM to diagnose the root cause and propose a fix as small source edits, validates them, then opens a draft Pull Request.

```
Loki error burst → sanitize → detect → triage → analyse → remediate → validate → GitHub draft PR
```

> **Status:** the core path works end-to-end. tailfix does not yet deduplicate repeated incidents, so a long outage can produce several draft PRs for the same error — see [Roadmap](#roadmap). Generated fixes are proposals: PRs are always drafts and need human review.

---

## Features

| Feature | Details |
|---|---|
| **Lossless Loki ingest** | Polls `query_range` and pages through every range, so no entry is dropped however many arrive; re-reads a lookback window for late entries; supports `none`, `basic` (incl. Grafana Cloud) and `bearer` auth with an optional tenant |
| **Persistent cursor** | With `state.kind: postgres` the Loki position survives restarts, so errors logged while tailfix was down are still read; a second instance waits as a hot standby |
| **Multiline stack traces** | Traces shipped one line per Loki entry (Java/Kotlin, Python, Go, Node) are joined back into one event |
| **Level detection** | Error level from Loki labels, JSON, logfmt or plain text (`ERROR`, `err`, `fatal`, `SEVERE`, …); a stack trace counts as an error even when logged at `INFO`/`WARN`; non-errors are ignored |
| **Burst detection** | Sliding-window detector fires when error rate or critical burst threshold is crossed |
| **Concurrent ingest workers** | Each `targets:` entry with a `loki_query` gets its own goroutine + detector — multiple repos are monitored fully in parallel |
| **Bounded pipeline concurrency** | Up to 5 LLM+GitHub pipelines run simultaneously; a channel semaphore prevents unbounded goroutine growth |
| **Graceful shutdown** | SIGTERM drains in-flight pipelines, each bounded by `pipeline.timeout` (default 10m), before the process exits |
| **Sensitive-data redaction** | Strips passwords, tokens, API keys, and `Authorization` headers from log messages before detection |
| **Stacktrace parsing** | Extracts up to 3 unique source file paths from any stack trace — generic path extractor covers most runtimes; JVM languages (Java, Kotlin) use class-name reconstruction |
| **Code-aware fixes** | Fetches the source files from the stack trace and the files named by the analysis from GitHub and gives them to the LLM as context |
| **Three-stage LLM pipeline** | Triage → root-cause analysis → remediation, each as a focused prompt with its own output budget |
| **Structured LLM output** | All LLM calls use JSON Schema (`tool_use`) — no brittle regex parsing; truncated responses (`max_tokens`) are detected and never used |
| **Edit-based patches** | The LLM returns search/replace edits (`old_text` → `new_text`) instead of whole files; each `old_text` must match exactly once |
| **Minimal LLM context** | The LLM receives the service name, the error pattern (first line of an error message, ≤ 120 chars, after redaction), a count summary, and source file contents — never raw log bodies |
| **Flow ID correlation** | Every pipeline run carries a `flow_id` through all log lines for end-to-end tracing |
| **Resilience stack** | Per-adapter retry, circuit breaker, rate limiter, and timeout via `failsafe-go`, on by default; only retryable errors (429, 5xx, timeouts, network) are retried |
| **Patch validation** | Before a PR is opened: edits must apply cleanly, touch only provided source files, and change something; Go files must still parse. Build and test checks belong to the target repo's CI |
| **Repair loop** | A rejected, truncated, or unparseable remediation is retried once with the diagnostics in the prompt (`pipeline.remediation_attempts`, default 2) |
| **Source-only edits** | Only `.java .kt .ts .tsx .js .jsx .py .go` files may be edited; dependency, build, CI, and config files and `.github/` are never touched |
| **Atomic, idempotent PRs** | All changed files land in one commit via the Git Data API on a branch named `tailfix/<incident>-<content hash>`; a retry reuses the branch and returns the existing PR |
| **Multi-repo routing** | One tailfix instance can monitor N services, each mapped to a different repo via the `targets:` config list; GitHub Enterprise via `scm.base_url` |
| **Docker Compose stack** | Loki + Promtail + Grafana + tailfix wired together; `docker compose up` starts everything |
| **Hexagonal architecture** | Ports & adapters — swap out Loki, the LLM, or GitHub without touching business logic |

---

## How it works

```mermaid
flowchart TD
    Loki["Loki\n(LogQL poll)"]
    Sanitize["Sanitize\n(redact secrets)"]
    Detect["Burst Detector\n(sliding window)"]
    Enrich["Enrich with Source\n(parse stacktrace → FetchFile)"]
    Triage["LLM Triage\n(actionable? severity?)"]
    Skip["Skip\n(status line explains why)"]
    Analyse["LLM Root-Cause Analysis\n(root cause + affected files)"]
    Context["Editable context\n(stack-trace files + affected files,\nsource paths only)"]
    Remediate["LLM Remediation\n(search/replace edits)"]
    Validate["Patch validation\n(apply + allowlist + Go syntax)"]
    PR["GitHub\nDraft PR"]
    Terminal["Terminal status\n(detect → plan → fix → PR URL)"]

    Loki -->|log event| Sanitize
    Sanitize --> Detect
    Detect -->|threshold not crossed| Detect
    Detect -->|incident fired| Enrich
    Enrich -->|source files attached| Triage
    Triage -->|not actionable| Skip
    Triage -->|actionable| Analyse
    Analyse --> Context
    Context -->|no editable source files| Skip
    Context --> Remediate
    Remediate -->|empty edits: fix is not in source| Skip
    Remediate --> Validate
    Validate -->|invalid / truncated: retry with diagnostics\nmax 2 attempts| Remediate
    Validate -->|attempts exhausted| Skip
    Validate -->|valid| PR
    PR --> Terminal
```

### Stage details

1. **Ingest** — Loki adapter polls `GET /loki/api/v1/query_range` every `poll_interval`, up to `now - delay`, and keeps requesting pages until a page comes back short, so bursts larger than `page_limit` are read completely. The cursor only advances after a whole range was read; a failed request is retried from the same cursor. Once a minute it also re-reads the last `lookback` window for entries that reached Loki late, dropping ones already seen. Stack-trace continuation lines are joined onto their header line per stream, the level is resolved (labels → JSON → logfmt → text, with the stack-trace override), and each entry becomes a `domain.LogEvent`. Only error-level events continue. A `flow_id` is attached to the context at the start of each incident run so every downstream log line can be correlated.

2. **Sanitize** — Before the event enters the detector, `sanitizer.Redact` replaces sensitive values with `[REDACTED]`. Patterns covered: `key=value`, `"key": "value"`, `key: value`, and `Authorization: Bearer/Basic <token>`. Case-insensitive.

3. **Detect** — Sliding-window detector accumulates events. It fires an `Incident` when either:
   - error rate ≥ `error_rate_threshold` (default 50 %) with ≥ `min_events` events in the window, **or**
   - critical-level burst ≥ `critical_burst_threshold` events in the window.
   After firing, the window is cleared. The detector also populates `Incident.Pattern` (first line of the most recent error-level message, max 120 chars) and `Incident.Summary` (a count sentence). Raw log bodies are never forwarded to the LLM.

4. **Enrich with source** — The stacktrace parser scans all event messages and extracts up to 3 unique source file paths. For each frame, `FetchFile` retrieves the file content from GitHub via the Contents API (`GET /repos/{owner}/{repo}/contents/{path}?ref={branch}`). Missing files are skipped — enrichment never blocks the pipeline.

5. **Triage** — LLM prompt asks: *is this actionable, what is the severity?* Uses a JSON Schema contract so the response is always valid JSON `{"actionable": bool, "severity": "low|medium|high|critical", "summary": "..."}`. Non-actionable incidents are skipped.

6. **Analyse** — LLM prompt includes severity, `Incident.Pattern`, `Incident.Summary`, and any fetched source files. Returns structured JSON `{"root_cause": "...", "affected_files": [...], "plan": "..."}`.

7. **Remediate** — The editable context is the enriched files plus any `affected_files` that exist in the repo, restricted to source files (see [Security](#security)). If there is nothing editable, the incident is skipped and the root cause and plan are printed. The LLM returns `{"edits": [{"path", "old_text", "new_text"}], "pr_title", "pr_body"}`. An empty `edits` list means the fix is not a source change (e.g. a dependency version): no PR is opened and the root cause and plan are printed for a human.

8. **Validate** — Edits are applied in order to the fetched content. A patch is rejected if any `old_text` is missing or ambiguous, a path is not an editable, provided source file, nothing changes, or a changed `.go` file no longer parses (`go/parser`). Rejected, truncated (`stop_reason: max_tokens`), or unparseable responses are sent back to the LLM with the diagnostics, up to `pipeline.remediation_attempts` (default 2) calls in total.

9. **Open PR** — The GitHub adapter creates one commit with all changed files via the Git Data API (tree → commit → ref) on branch `tailfix/<incident-id>-<content hash>` and opens a draft pull request against `base_branch`. If an open PR for that branch already exists (e.g. after a retry), it is returned instead of opening a duplicate.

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

- Go 1.27+
- A running Loki instance (or use the Docker Compose stack below)
- An Anthropic API key
- A GitHub fine-grained personal access token for the target repos with **Contents: read & write** and **Pull requests: read & write**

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
🔴 Error detected: NullPointerException in com.example.UserService in api-gateway (75% error rate, 12 events)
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

# ── Burst detection ───────────────────────────────────────────────────────────
detect:
  window: 60s             # sliding window size (default: 60s)
  min_events: 5           # minimum events before thresholds are checked (default: 5)
  error_rate_threshold: 0.5      # 0–1, fraction of events at level error/critical (default: 0.5)
  critical_burst_threshold: 3    # absolute count of critical-level events (default: 3)

# ── LLM ───────────────────────────────────────────────────────────────────────
llm:
  kind: anthropic         # "anthropic" | "stub"
  model: claude-opus-5-5     # default
  base_url: ""            # default: https://api.anthropic.com
  timeout: 2m             # per LLM call, also the LLM per-attempt timeout (default: 2m)

# ── Pipeline ──────────────────────────────────────────────────────────────────
pipeline:
  timeout: 10m            # deadline for one incident run, also bounds shutdown drain (default: 10m)
  remediation_attempts: 2 # remediation calls per incident, >= 1 (default: 2)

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
  base_url: ""            # default: https://api.github.com; set for GitHub Enterprise (applies to targets too)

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
```

Unknown keys in `config.yaml` are rejected at startup, so typos and removed options fail loudly.

### Environment variables

| Variable | Required | Description |
|---|---|---|
| `TAILFIX_ANTHROPIC_API_KEY` | when `llm.kind: anthropic` | Anthropic API key |
| `TAILFIX_GITHUB_TOKEN` | when `scm.kind: github` or `targets:` is set | GitHub fine-grained token with Contents and Pull requests read & write on the target repos (organisations may require admin approval) |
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

- **What is stored (phase 8):** the Loki cursor per source (`ingest_cursors` table). Schema migrations are embedded in the binary and applied on startup.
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

The parser extracts up to **3 unique source file paths** from incident log messages.

| Language | Input example | Resolved path |
|---|---|---|
| Java | `at com.example.service.UserService.getUser(UserService.java:42)` | `src/main/java/com/example/service/UserService.java` |
| Kotlin | `at com.example.service.UserService.getUser(UserService.kt:42)` | `src/main/kotlin/com/example/service/UserService.kt` |
| TypeScript / Node | `at handler (/app/src/services/UserService.ts:42:15)` | `src/services/UserService.ts` |
| Go | `src/main.go:42 +0x1a8` | `src/main.go` |
| Python | `File "src/services/user.py", line 42` | `src/services/user.py` |

Frames from `node_modules`, `vendor`, `site-packages`, and `.venv` are silently skipped. If a file cannot be fetched (404, network error, etc.) it is skipped — enrichment is best-effort and never blocks the pipeline.

---

## Sensitive-data redaction

All log messages are scrubbed before detection, so the error pattern sent to the LLM is already redacted. Patterns matched (case-insensitive):

| Pattern | Example input | Redacted output |
|---|---|---|
| `key=value` | `password=hunter2` | `password=[REDACTED]` |
| `"key": "value"` (JSON) | `{"token": "abc123"}` | `{"token": "[REDACTED]"}` |
| `key: value` (YAML / structured log) | `api_key: sk-abc` | `api_key: [REDACTED]` |
| Authorization header | `Authorization: Bearer eyJ...` | `Authorization: Bearer [REDACTED]` |

Covered keys: `password`, `passwd`, `pwd`, `token`, `api_key`, `apikey`, `secret`, `credential`, `private_key`, `client_secret` (and hyphenated variants).

### What is sent to the LLM

- the service name,
- `Incident.Pattern` — first line of the most recent error-level message, ≤ 120 chars, after redaction,
- `Incident.Summary` — e.g. `"12 events in api-gateway (75% errors)"`,
- the error rate and event count,
- **the contents of source files** fetched from the repository (stack-trace files and files named by the analysis).

Raw log bodies and stack traces are not sent; stack traces are only parsed locally to find file paths.

---

## Security

The LLM proposes edits; Go code decides what reaches GitHub. The model has no tools and cannot open PRs, delete branches, or touch other repositories.

- **Source files only** — edits are accepted only for `.java`, `.kt`, `.ts`, `.tsx`, `.js`, `.jsx`, `.py`, `.go`. Dependency, build, CI, and configuration files (`pom.xml`, `build.gradle(.kts)`, `package.json`, lockfiles, `go.mod`, `Dockerfile`, `Makefile`, `Jenkinsfile`, …) are never edited. tailfix fixes the current code; it does not add libraries or change project configuration.
- **Forbidden paths** — `.github/**`, `.git/**`, absolute paths, and any path containing `..` are always rejected.
- **No new files** — every edit must target an existing file that was given to the model as context.
- **Draft PRs** — every PR is a draft and needs human review before merging.

---

## Resilience

Every LLM and SCM adapter is wrapped in a `resilience.Executor[T]` built once at startup. Resilience is enabled by default (`resilience.DefaultConfig()`); YAML overrides individual fields. Policies, outermost first:

1. **Rate limiter** — smooth limiter, `max_executions` per `period`, waiting at most `max_wait_time`.
2. **Circuit breaker** — opens after `failure_threshold` consecutive failures; closes after `success_threshold` successes; stays open for `delay`.
3. **Retry** — up to `max_retries` retries with exponential back-off between `initial_delay` and `max_delay`. Only retryable errors are retried: HTTP 429, 5xx (including Anthropic's 529 overloaded), per-attempt timeouts, and network errors. 4xx errors (e.g. a 403 from a token without write access), decode errors, and truncated LLM output fail immediately.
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
│   │   ├── llm/anthropic/   # Anthropic Claude adapter (tool_use structured output)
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
├── Dockerfile               # Multi-stage build (golang:1.27-alpine → alpine:3.20)
└── docker-compose.yml       # Full local stack
```

---

## Roadmap

- **Phase 8 — reliable ingest (delivered):** paginated, lossless Loki polling with lookback for late entries, Loki auth (`none` / `basic` / `bearer`, tenant), multiline stack-trace reassembly, format-agnostic level detection, PostgreSQL state store with a persistent cursor and standby instances, and `_FILE` secrets.
- **Phase 9 — error signatures and PR dedup:** stack-trace parsing for Java, Kotlin, TypeScript, Python and Go mapped onto the repository tree; an error signature (service + error type + first in-repo frame) so one error produces one PR; detection per signature; dedup against GitHub (open PR → skip, merged/closed → new PR referencing the previous one, `tailfix:ignore` label to silence); a GitHub issue with the analysis when an error is not fixable in code; configurable branch names such as `bug/PAY-3f9a1c-nullpointer-findbyuser`.
- **Phase 10 — CI feedback loop:** watch CI on the draft PR via the GitHub Checks API; when CI fails, feed the failure back to the LLM and push a follow-up commit (bounded attempts), or comment on the PR when giving up.

Until phase 9 ships, a long outage can produce several draft PRs for the same error, and incident IDs restart on every process restart.
