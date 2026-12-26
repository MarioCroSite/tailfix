# Contributing to tailfix

Thank you for helping. Bug reports, ideas and pull requests are all welcome.

## Report a bug or suggest a feature

Open an [issue](https://github.com/MarioCroSite/tailfix/issues/new/choose). Remove tokens, passwords and customer data from any logs you paste.

Found a security problem? Do not open an issue. See [SECURITY.md](SECURITY.md).

## Send a pull request

For anything larger than a small fix, open an issue first, so we can agree on the approach.

1. Fork the repository and create a branch.
2. Make the change, with a test that fails without it.
3. Run the checks:

   ```bash
   make fmt     # format
   make lint    # linter
   make test    # tests
   ```
4. Open the pull request and say what changes and why.

You need Go in the version named in `go.mod`. Docker is needed only for `make test-integration`, which runs the PostgreSQL tests. No API key is needed: the tests use fake servers.

## How the code is organised

[docs/development.md](docs/development.md) explains the architecture and how to add a log source, an AI provider or a code host. The most important rule: the core (`domain`, `ports`, `usecases`) never imports an adapter. A test checks this.

## Commit messages

Use a short prefix, as in the existing history: `feat:`, `fix:`, `docs:`, `refactor:`, `test:` or `chore:`.

## Licence

By contributing you agree that your work is released under the [MIT License](LICENSE).
