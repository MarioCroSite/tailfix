# Configuration

All settings, secrets, stored state and the Docker Compose stack. Start with the [README](../README.md).

## Use it with your own Loki

This is all you need if your logs are already in Loki. tailfix uses its defaults for everything else.

**1. `config.yaml`:** change the four marked values.

```yaml
ingest:
  kind: loki
  url: http://loki.example.com:3100      # 1. your Loki
  query: '{service="payment-api"}'       # 2. the logs of your app

llm:
  kind: anthropic

scm:
  kind: github
  owner: your-name                       # 3. GitHub user or organisation
  repo: your-repo                        # 4. the repository with the app's code
  base_branch: main

pipeline:
  max_runs_per_hour: 2                   # keeps the cost low while you try it out
```

**2. `.env`:** the keys go here, never in `config.yaml`.

```bash
TAILFIX_ANTHROPIC_API_KEY=YOUR_ANTHROPIC_API_KEY
TAILFIX_GITHUB_TOKEN=YOUR_GITHUB_TOKEN
```

The GitHub token needs the permissions listed under [Environment variables](#environment-variables).

**3. Start it** in the folder with both files:

```bash
docker run --env-file .env -v ./config.yaml:/config.yaml:ro ghcr.io/mariocrosite/tailfix:0.1.0
```

It works when you see `tailfix started`. From then on it reads new errors; older ones are not analysed.

| If | Then |
|---|---|
| Loki runs on the same computer | Inside Docker, `localhost` is the container itself. With Docker Desktop, use `http://host.docker.internal:3100` |
| Loki needs a login (Grafana Cloud) | Add `ingest.auth`, see the full reference below |
| you are not sure about `query` | Try it in Grafana under Explore first. It must show your app's errors |
| you have several apps in different repositories | Add `targets`, see the full reference below |
| tailfix should continue where it stopped after a restart | Set `state.kind: postgres` and `TAILFIX_DATABASE_URL`. Without it, errors logged while tailfix is off are missed |

## Full reference

Everything you can set in `config.yaml`:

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
| `TAILFIX_GITHUB_TOKEN` | when `scm.kind: github` or `targets:` is set | GitHub fine-grained token on the target repos with **Contents, Pull requests and Issues: read & write**, **Commit statuses: read** and **Actions: read & write** (the last two for the CI feedback loop; organisations may require admin approval) |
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
