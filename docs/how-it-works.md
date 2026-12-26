# How tailfix works

Every step in detail. For the short version with pictures, see the [README](../README.md).

## The pipeline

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

4. **Detect, dedup and enrich** — The detector keeps a window per (repository, signature). When a signature reaches `detect.min_occurrences` within `detect.window`, tailfix waits `detect.collect_for` (counted from when the error reached it) for more events, then checks GitHub (see [Deduplication](#deduplication)). If it proceeds, the in-repo files from the stack trace (up to 3) are fetched as context. `Incident.Pattern` (first line, ≤ 120 chars) and `Incident.Summary` are what the LLM sees of the logs — raw log bodies are never forwarded.

5. **Triage** — LLM prompt asks: *is this actionable, what is the severity?* Uses a JSON Schema contract so the response is always valid JSON `{"actionable": bool, "severity": "low|medium|high|critical", "summary": "..."}`. Non-actionable incidents end with a "Not a code fix" issue.

6. **Analyse** — LLM prompt includes severity, `Incident.Pattern`, `Incident.Summary`, and any fetched source files. Returns structured JSON `{"root_cause": "...", "affected_files": [...], "plan": "..."}`.

7. **Remediate** — The editable context is the enriched files plus any `affected_files` that exist in the repo, restricted to source files (see [Security](#security)). If there is nothing editable, a "Not a code fix" issue records the root cause and plan. The LLM returns `{"edits": [{"path", "old_text", "new_text"}], "pr_title", "pr_body"}`. An empty `edits` list means the fix is not a source change (e.g. a dependency version): instead of a PR, an issue records the root cause and plan for a human.

8. **Validate** — Edits are applied in order to the fetched content. A patch is rejected if any `old_text` is missing or ambiguous, a path is not an editable, provided source file, nothing changes, or a changed `.go` file no longer parses (`go/parser`). Rejected, truncated (`stop_reason: max_tokens`), or unparseable responses are sent back to the LLM with the diagnostics, up to `pipeline.remediation_attempts` (default 2) calls in total. When they are exhausted, a "No valid fix found" issue is opened.

9. **Open PR** — Right before opening, GitHub is checked again for the signature. The GitHub adapter creates one commit with all changed files via the Git Data API (tree → commit → ref) on the configured branch (e.g. `bug/TAILFIX-3f9a1c-nullpointer-userservice-getuser`, `-2`, `-3` for later attempts) and opens a draft pull request against `base_branch` titled `[TAILFIX-3f9a1c] …`, labelled `tailfix`, with a hidden `<!-- tailfix:signature=… -->` marker. The branch name is deterministic, so a run interrupted by a restart resumes: an open PR on that branch is reused (and missing labels are added), and a leftover branch without a PR is force-updated.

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
- **Both check runs and legacy commit statuses** count; tailfix never declares success while any check is red or a workflow run is unfinished (jobs waiting for others through `needs:` are not listed as checks yet). GitHub gives fine-grained tokens no access to check runs, so with them tailfix reads the GitHub Actions jobs instead. Checks that other GitHub Apps report are then not seen; use a classic token with the `repo` scope if you need them.
- **Repeated failures do not run up costs.** When a check of the PR fails after the LLM was asked (unusable answer, timeout, rejected push), the wait before the next try doubles, and after 5 failures in a row tailfix comments and stops. LLM and GitHub outages do not count.
- **CI that takes longer** than ~30 minutes per run may need a larger `ci.max_watch` (worst case ≈ first run + re-run + 3 × (fix run + re-run)).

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

## Security

The LLM proposes edits; Go code decides what reaches GitHub. The model has no tools and cannot open PRs, delete branches, or touch other repositories.

- **Source files only** — edits are accepted only for `.java`, `.kt`, `.ts`, `.tsx`, `.js`, `.jsx`, `.py`, `.go`. Dependency, build, CI, and configuration files (`pom.xml`, `build.gradle(.kts)`, `package.json`, lockfiles, `go.mod`, `Dockerfile`, `Makefile`, `Jenkinsfile`, …) are never edited. tailfix fixes the current code; it does not add libraries or change project configuration.
- **Forbidden paths** — `.github/**`, `.git/**`, absolute paths, and any path containing `..` are always rejected.
- **No new files** — every edit must target an existing file that was given to the model as context.
- **Draft PRs** — every PR is a draft and needs human review before merging.
- **Existing tests are never changed** — in a test file (`src/test/`, `*Test.java`, `*.spec.ts`, `test_*.py`, `*_test.go`, …) an edit may only insert whole new lines before or after existing code, and never `@Disabled`, `.skip(`, `t.Skip`, `pytest.mark.skip` and similar. Commenting out, wrapping or editing an assertion is rejected.
- **Nobody is notified by accident** — `@Transactional` and similar words in generated text are published so that GitHub does not treat them as mentions.
- **Hands off once a human steps in** — CI follow-up commits are pushed without force and only while the PR is a draft whose head is tailfix's own last commit.

## Resilience

Every LLM and SCM adapter is wrapped in a `resilience.Executor[T]` built once at startup. Resilience is enabled by default (`resilience.DefaultConfig()`); YAML overrides individual fields. Policies, outermost first:

1. **Rate limiter** — smooth limiter, `max_executions` per `period`, waiting at most `max_wait_time`.
2. **Circuit breaker** — opens after `failure_threshold` consecutive failures; closes after `success_threshold` successes; stays open for `delay`.
3. **Retry** — up to `max_retries` retries with exponential back-off between `initial_delay` and `max_delay`. Only retryable errors are retried: HTTP 429, 5xx (including Anthropic's 529 overloaded), per-attempt timeouts (not for LLM calls, which are long and may have been billed), and network errors. 4xx errors (e.g. a 403 from a token without write access), decode errors, and truncated LLM output fail immediately.
4. **Timeout** — per attempt: `resilience.timeout.timeout` for SCM calls, `llm.timeout` for LLM calls.

Because CB and RL are stateful, the executor is constructed once (not per call), so failure counts and token buckets accumulate correctly across requests.

## Feature reference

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
