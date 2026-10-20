# tailfix

Real-time SRE agent. Polls Loki for error bursts, reads the relevant source files from GitHub, asks an LLM to diagnose the root cause and write a patch, then opens a draft Pull Request — all within seconds of an incident firing.

```
Loki error burst → detect → sanitize → triage → analyse → remediate → validate → GitHub draft PR
```

---

## Features

| Feature | Details |
|---|---|
| **Loki ingest** | Long-polls the Loki HTTP API with a configurable LogQL query |
| **Burst detection** | Sliding-window detector fires when error rate or critical burst threshold is crossed |
| **Concurrent ingest workers** | Each `targets:` entry with a `loki_query` gets its own goroutine + detector — multiple repos are monitored fully in parallel |
| **Bounded pipeline concurrency** | Up to 5 LLM+GitHub pipelines run simultaneously; a channel semaphore prevents unbounded goroutine growth |
| **Graceful shutdown** | SIGTERM drains in-flight pipelines with a 5-minute ceiling before the process exits |
| **Sensitive-data redaction** | Strips passwords, tokens, API keys, and `Authorization` headers before any log line reaches the LLM |
| **Stacktrace parsing** | Extracts up to 3 unique source file paths from any stack trace — generic path extractor covers most runtimes; JVM languages (Java, Kotlin) use class-name reconstruction |
| **Code-aware fixes** | Fetches the actual source files from GitHub and injects them as context into every LLM prompt |
| **Three-stage LLM pipeline** | Triage → root-cause analysis → code patch generation, each as a focused prompt |
| **Structured LLM output** | All LLM calls use JSON Schema (`tool_use`) — no brittle regex parsing |
| **HIPAA-aware prompts** | Only the error signature (`Pattern`) and a count sentence (`Summary`) are sent to the LLM; raw log bodies stay local |
| **Flow ID correlation** | Every pipeline run carries a `flow_id` through all log lines for end-to-end tracing |
| **Resilience stack** | Per-adapter retry, circuit breaker, rate limiter, and timeout via `failsafe-go`; policies are stateful and built once at startup |
| **Go code validator** | Generated patches are parsed, formatted, and vetted (`go/parser` + `gofmt -l` + `go vet`) in a sandboxed temp module before the PR is opened |
| **Multi-repo routing** | One tailfix instance can monitor N services, each mapped to a different repo via the `targets:` config list |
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
    Skip["Skip\n(not actionable)"]
    Analyse["LLM Root-Cause Analysis\n(root cause + affected files)"]
    Remediate["LLM Remediation\n(generate patch)"]
    Validate["Code Validator\n(parse + fmt + vet)"]
    PR["GitHub\nDraft PR"]
    Terminal["Terminal status\n(detect → plan → fix → PR URL)"]

    Loki -->|log event| Sanitize
    Sanitize --> Detect
    Detect -->|threshold not crossed| Detect
    Detect -->|incident fired| Enrich
    Enrich -->|source files attached| Triage
    Triage -->|not actionable| Skip
    Triage -->|actionable| Analyse
    Analyse --> Remediate
    Remediate --> Validate
    Validate -->|invalid patch| Remediate
    Validate -->|valid| PR
    PR --> Terminal
```

### Stage details

1. **Ingest** — Loki adapter polls `GET /loki/api/v1/query_range` every `poll_interval`. Each log entry becomes a `domain.LogEvent` (timestamp, level, service, message). A `flow_id` is attached to the context at the start of each incident run so every downstream log line can be correlated.

2. **Sanitize** — Before the event enters the detector, `sanitizer.Redact` replaces sensitive values with `[REDACTED]`. Patterns covered: `key=value`, `"key": "value"`, `key: value`, and `Authorization: Bearer/Basic <token>`. Case-insensitive.

3. **Detect** — Sliding-window detector accumulates events. It fires an `Incident` when either:
   - error rate ≥ `error_rate_threshold` (default 50 %) with ≥ `min_events` events in the window, **or**
   - critical-level burst ≥ `critical_burst_threshold` events in the window.
   The detector also populates `Incident.Pattern` (the common error signature — first line of the most recent error, max 120 chars) and `Incident.Summary` (a count sentence). Only these two fields — never raw log bodies — are forwarded to the LLM.

4. **Enrich with source** — The stacktrace parser scans all event messages and extracts up to 3 unique source file paths. For each frame, `FetchFile` retrieves the file content from GitHub via the Contents API (`GET /repos/{owner}/{repo}/contents/{path}?ref={branch}`). Errors are silently skipped — enrichment never blocks the pipeline.

5. **Triage** — LLM prompt asks: *is this actionable, what is the severity?* Uses a JSON Schema contract so the response is always valid JSON `{"actionable": bool, "severity": "low|medium|high|critical", "summary": "..."}`. Non-actionable incidents are skipped. The LLM call goes through the resilience stack (retry → circuit breaker → rate limiter → timeout).

6. **Analyse** — LLM prompt includes severity, `Incident.Pattern`, `Incident.Summary`, and any fetched source files. Returns structured JSON `{"root_cause": "...", "affected_files": [...], "plan": "..."}`.

7. **Remediate** — LLM prompt includes root cause, plan, affected files, and source context. Returns structured JSON `{"files": {"path": "full content"}, "pr_title": "fix: ...", "pr_body": "..."}`.

8. **Validate** — For Go patches, `validator.GoValidator` runs `go/parser` + `gofmt -l` + `go vet` in a sandboxed temp module (`GOPROXY=off`, `CGO_ENABLED=0`, no secrets in env). Invalid patches are logged and the incident is skipped.

9. **Open PR** — GitHub adapter creates a branch, commits the patched files, and opens a draft pull request against `base_branch`.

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
        Prompts["prompts\n(HIPAA-aware prompt builders)"]
    end

    subgraph resilience["internal/resilience"]
        Executor["Executor[T]\n(retry / CB / RL / timeout)"]
    end

    subgraph validator["internal/validator"]
        GoVal["go.go\n(parse + fmt + vet)"]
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
        CodeValidator["CodeValidator"]
        SchemaFor["SchemaFor[T]()"]
    end

    subgraph domain["internal/domain"]
        LogEvent["LogEvent"]
        Incident["Incident\n(+Pattern, +Summary)"]
        SourceFile["SourceFile"]
        Patch["Patch"]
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
    Pipeline --> GoVal
    AnthropicA --> Executor
    LokiA -.->|implements| LogSource
    AnthropicA -.->|implements| LLMProvider
    GithubA -.->|implements| PRTarget
    GithubA -.->|implements| FileFetcher
    StubA -.->|implements| LLMProvider
    GoVal -.->|implements| CodeValidator
```

---

## Quick start

### Prerequisites

- Go 1.21+
- A running Loki instance (or use the Docker Compose stack below)
- An Anthropic API key
- A GitHub personal access token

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
  query: '{app="my-service", level="error"}'
  poll_interval: 10s      # default: 5s

# ── Burst detection ───────────────────────────────────────────────────────────
detect:
  window: 60s             # sliding window size (default: 60s)
  min_events: 5           # minimum events before thresholds are checked (default: 5)
  error_rate_threshold: 0.5      # 0–1, fraction of events at level error/critical (default: 0.5)
  critical_burst_threshold: 3    # absolute count of critical-level events (default: 3)

# ── LLM ───────────────────────────────────────────────────────────────────────
llm:
  kind: anthropic         # "anthropic" | "stub"
  model: claude-sonnet-4-6   # default

# ── Resilience ────────────────────────────────────────────────────────────────
resilience:
  retry:
    max_attempts: 3       # default: 3
    initial_delay: 500ms  # default: 500ms
    max_delay: 10s        # default: 10s
  circuit_breaker:
    failure_threshold: 5  # consecutive failures before opening (default: 5)
    success_threshold: 2  # successes needed to close again (default: 2)
    open_duration: 30s    # how long to stay open (default: 30s)
  rate_limiter:
    max_executions: 10    # calls per period (default: 10)
    period: 1s            # default: 1s
  timeout: 30s            # per-call timeout (default: 30s)

# ── Single-repo SCM (fallback / catch-all) ────────────────────────────────────
scm:
  kind: github            # "github" | "nop" (default: nop)
  owner: myorg
  repo: my-service
  base_branch: main

# ── Multi-repo routing ────────────────────────────────────────────────────────
# Maps Loki service labels to individual repos.
# When a service matches an entry, that repo is used; otherwise scm.* is the fallback.
# loki_query: if set, a dedicated Loki reader goroutine is launched for this service.
# loki_url:   optional override; falls back to ingest.url.
targets:
  - service: spring-demo
    repo_url: https://github.com/myorg/spring-demo.git
    base_branch: main
    loki_query: '{service="spring-demo", level="error"}'  # dedicated reader
  - service: payments-api
    repo_url: https://github.com/myorg/payments-api.git
    base_branch: develop
    loki_url: http://loki-eu:3100                         # different Loki instance
    loki_query: '{service="payments-api", level="error"}'

# ── Output ────────────────────────────────────────────────────────────────────
output:
  dir: ./out              # local patch output directory (default: ./out)
```

### Environment variables

| Variable | Required | Description |
|---|---|---|
| `TAILFIX_ANTHROPIC_API_KEY` | when `llm.kind: anthropic` | Anthropic API key |
| `TAILFIX_GITHUB_TOKEN` | when `scm.kind: github` or `targets:` is set | GitHub personal access token (`repo` scope) |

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
    loki_query: '{service="spring-demo", level="error"}'
  - service: payments-ts
    repo_url: https://github.com/myorg/payments-ts.git
    base_branch: develop
    loki_query: '{service="payments-ts", level="error"}'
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

All log messages are scrubbed before reaching the LLM. Patterns matched (case-insensitive):

| Pattern | Example input | Redacted output |
|---|---|---|
| `key=value` | `password=hunter2` | `password=[REDACTED]` |
| `"key": "value"` (JSON) | `{"token": "abc123"}` | `{"token": "[REDACTED]"}` |
| `key: value` (YAML / structured log) | `api_key: sk-abc` | `api_key: [REDACTED]` |
| Authorization header | `Authorization: Bearer eyJ...` | `Authorization: Bearer [REDACTED]` |

Covered keys: `password`, `passwd`, `pwd`, `token`, `api_key`, `apikey`, `secret`, `credential`, `private_key`, `client_secret` (and hyphenated variants).

Beyond redaction, the **HIPAA-aware prompt design** means raw log bodies never leave the local process. Only `Incident.Pattern` (common error signature, ≤ 120 chars) and `Incident.Summary` (e.g. `"12 events in api-gateway (75% errors)"`) are included in LLM requests.

---

## Resilience

Every LLM and SCM adapter is wrapped in a `resilience.Executor[T]` built once at startup. The executor applies four policies in order:

1. **Timeout** — cancels the call after `resilience.timeout` (default 30 s).
2. **Rate limiter** — smooth token-bucket limits calls to `max_executions` per `period`.
3. **Circuit breaker** — opens after `failure_threshold` consecutive failures; closes after `success_threshold` successes; stays open for `open_duration`.
4. **Retry** — up to `max_attempts` attempts with exponential back-off between `initial_delay` and `max_delay`.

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
│  │ Grafana  │ ◀────────────  └─────────────────┘  │
│  │  :3000   │                                     │
│  └──────────┘                                     │
└──────────────────────────────────────────────────┘
```

```bash
# 1. Copy and fill in API keys
cp .env.example .env
# edit .env: TAILFIX_ANTHROPIC_API_KEY + TAILFIX_GITHUB_TOKEN

# 2. Start the stack
docker compose up --build -d

# 3. Open Grafana
open http://localhost:3000   # Loki is pre-configured as a datasource

# 4. Tear down
docker compose down -v
```

Promtail uses Docker service discovery — it automatically scrapes stdout/stderr from all containers on the Docker socket and ships them to Loki tagged with the `service` label.

To use real providers, edit `docker/tailfix/config.yaml` and change `llm.kind: stub → anthropic` and `scm.kind: nop → github`.

---

## Development

```bash
make build    # compile to bin/tailfix
make test     # go test ./...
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
       OpenDraftPR(ctx context.Context, patch domain.Patch) (string, error)
   }
   ```
2. Add a case to the `switch cfg.SCM.Kind` block in `internal/app/app.go`.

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
│   ├── domain/              # Pure value types (LogEvent, Incident, Patch, SourceFile)
│   ├── obs/                 # Structured logger, flow ID helpers, terminal status printer
│   ├── ports/               # Interfaces + SchemaFor[T]() + LLMResponse.Decode()
│   ├── resilience/          # Executor[T]: retry / circuit breaker / rate limiter / timeout
│   ├── sanitizer/           # Sensitive-data redaction
│   ├── stacktrace/          # Multi-language stack frame parser
│   ├── validator/           # Go code validator (parse + fmt + vet in sandbox)
│   └── usecases/
│       ├── detect/          # Sliding-window burst detector (populates Pattern + Summary)
│       └── pipeline/        # Triage → analyse → remediate pipeline
├── docker/                  # Loki, Promtail, Grafana, tailfix config files
├── Dockerfile               # Multi-stage build (golang:1.27-alpine → alpine:3.20)
└── docker-compose.yml       # Full local stack
```
