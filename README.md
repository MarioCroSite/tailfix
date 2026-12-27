# tailfix

[![CI](https://github.com/MarioCroSite/tailfix/actions/workflows/ci.yml/badge.svg)](https://github.com/MarioCroSite/tailfix/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/MarioCroSite/tailfix)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**tailfix watches your logs, finds the bug behind an error and opens a draft pull request with the fix.**

You no longer have to spot the error in Grafana, dig through the stack trace and find the line that broke. You get a pull request to review.

![Three panels. Your app throws an error and it lands in the logs. tailfix, a fox, finds the bug and writes a small fix. You review the draft pull request and decide.](art/story.svg)

> Every fix is a proposal. Pull requests are always drafts, and tailfix never merges anything.

## An example, step by step

*The pictures are drawings with example data. The colours always mean the same: orange is tailfix, blue is you and your apps, red is an error, green is a fix, purple is an outside service and yellow is a limit or a warning.*

### 1. Something breaks

`payment-api` starts logging a `NullPointerException`. The logs are in Loki, and you would see them in Grafana like this:

![Logs of payment-api in Grafana: normal traffic, then a burst of NullPointerException errors from UserService.java line 42](art/error-in-logs.svg)

### 2. tailfix notices

It reads the same logs from Loki. Twelve copies of one error count as **one** problem, not twelve. tailfix finds the line that failed, reads that file from GitHub and asks Claude for the cause and a small fix.

![Five steps: read every new line in Loki, hide passwords, tokens and keys, group copies of one error, ask Claude for the cause and a small fix, check the fix and open a draft PR](art/steps.svg)

While it works, it tells you what it is doing:

```text
🔴 Error detected [3f9a1c]: java.lang.NullPointerException: user is null in payment-api (12 occurrences)
📋 Plan: return 404 when the user does not exist instead of dereferencing null
🔧 Working on fix...
✅ Done! Draft PR: https://github.com/acme/payments/pull/42
```

### 3. You get a draft pull request

It explains the cause and changes only what is needed. You review it, change it if you like, and merge it yourself.

![Draft pull request with the cause, a small change in UserService.java and passing checks. Now it is your turn: read it, change it, merge it or close it.](art/draft-pull-request.svg)

## What if the bug is not in the code?

Then there is **no pull request**. A null check does not help when the database is down. tailfix opens a GitHub **issue** instead, with the cause and what to do about it.

![Bug in the code: draft pull request with the fix. Cause somewhere else: issue, no pull request. Somebody is already on it: nothing.](art/decision.svg)

Such an issue looks like this:

![The database is down, so tailfix opens an issue with the root cause, a suggested action and a sample log line](art/issue.svg)

You also get an issue when the bug is in the code but tailfix could not write a valid fix.

The AI makes this decision, so it can be wrong. That is why a human always reviews the result. If you close the pull request or issue and the error comes back, tailfix tries again. To silence an error for good, put the label `tailfix:ignore` on its pull request or issue.

## What happens after the pull request?

tailfix keeps an eye on your CI (GitHub Actions) until the checks are green or it needs you:

![All green: done. tailfix broke it: up to three more fixes. Something else broke it: one re-run, then a comment. You step in: tailfix stops.](art/ci-loop.svg)

## The whole picture

![Your apps send logs to Loki, where you look at them with Grafana. tailfix reads the same logs, asks Claude for the cause and the fix, works with code, pull requests, issues and CI on GitHub, and remembers in PostgreSQL what it already read.](art/whole-picture.svg)

## Try it

You need Docker, an [Anthropic API key](https://platform.claude.com/) and a [GitHub token](docs/configuration.md#environment-variables). Start with a test repository.

**1. Get tailfix and add your keys**

```bash
git clone https://github.com/MarioCroSite/tailfix.git
cd tailfix
cp .env.example .env      # then fill in the three values
```

Use only letters and digits in the database password, because it becomes part of a URL.

**2. Point it at your repository** in `docker/tailfix/config.yaml`. Change the existing `llm` and `scm` blocks and add `pipeline`:

```yaml
llm:
  kind: anthropic

scm:
  kind: github
  owner: your-name
  repo: your-repo
  base_branch: main

pipeline:
  max_runs_per_hour: 2    # keeps the cost low while you try it out
```

**3. Start it**

```bash
docker compose up --build -d
docker compose logs -f tailfix
```

This starts tailfix together with Loki, Grafana (<http://localhost:3000>) and PostgreSQL. Start your app with Docker Compose too and trigger an error in it. tailfix waits 30 seconds for repeats before it starts working.

> **Stop your other Docker Compose projects first.** tailfix reads the logs of all of them, and would look for their bugs in the repository you set above. To watch only one app, change `query` in the same file, for example to `'{service="payment-api"}'`.

**Already have Loki?** Then you need only [one short `config.yaml` and two keys](docs/configuration.md#use-it-with-your-own-loki). The same page covers Grafana Cloud and several repositories. You can also [run tailfix without Docker](docs/development.md#run-without-docker).

## Is it safe?

![Every suggestion from Claude passes four gates: only code, existing tests stay, the fix must apply, always a draft. Anything else is thrown away.](art/safety.svg)

| Question | Answer |
|---|---|
| Can it merge or deploy? | No. It only opens draft pull requests and issues. |
| What can it change? | Only existing source files: Java, Kotlin, TypeScript, JavaScript, Python and Go. Files such as `pom.xml`, `package.json`, `application.yml` and CI workflows are never touched. Settings written as code, such as `settings.py`, count as source files. |
| Can it "fix" a test to get green? | No. Existing test code is never changed or removed. It may only add a new test to an existing test file. |
| What does the AI see? | The service name, the first line of the error, the source files involved and, if CI fails, the change and part of the CI log. Known kinds of passwords, tokens and keys are removed from log text. Source files are sent as they are. |
| Can the cost run away? | Every analysis is paid for with your Anthropic key. By default at most 10 errors are analysed per hour, and each pull request gets at most 3 follow-up fixes. An error that already has an open pull request or issue costs nothing. |

More in [Security](docs/how-it-works.md#security) and [What is sent to the LLM](docs/how-it-works.md#what-is-sent-to-the-llm).

## Good to know

- **Start with a test repository.** See how tailfix works there before you use it on a real project.
- Logs must be in **Loki** and code on **GitHub** (GitHub Enterprise works too).
- Only **GitHub Actions** logs can be read when CI fails. Other CI systems are seen as passed or failed, if they report a commit status.
- The more complete the stack trace in your logs, the better the fix.

## Documentation

| Read this | To learn about |
|---|---|
| [How it works](docs/how-it-works.md) | every step, duplicate detection, CI watching, redaction, security, all features |
| [Configuration](docs/configuration.md) | all settings, tokens and permissions, several repositories, PostgreSQL, Docker Compose |
| [Development](docs/development.md) | building, testing, architecture, adding a new log source or AI provider |

## Contributing

Ideas, bug reports and pull requests are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md). Please report security problems privately, as described in [SECURITY.md](SECURITY.md).

## What is next

- Webhooks instead of polling, for a faster reaction
- Reading logs from CI systems other than GitHub Actions
- A GitHub App identity (`tailfix[bot]`)

## License

tailfix is released under the [MIT License](LICENSE). The Patrick Hand font in `art/src/font/` is under the [SIL Open Font License](art/src/font/OFL.txt).
