# Security

## Report a vulnerability

Please report it privately: [open a security advisory](https://github.com/MarioCroSite/tailfix/security/advisories/new). Do not open a public issue.

Describe what an attacker could do and how to reproduce it. Leave out real tokens and customer data.

## Supported versions

Only the latest release gets security fixes.

## What tailfix can access

tailfix reads your logs and source code, sends parts of them to an AI provider, and writes to your repositories. How it limits this is described in [Security](docs/how-it-works.md#security) and [What is sent to the LLM](docs/how-it-works.md#what-is-sent-to-the-llm).

Reports about these are especially welcome:

- a secret in the logs that is not removed before it leaves tailfix
- log text or source code that makes tailfix change something it should not
- a way around the rules for which files may be edited
