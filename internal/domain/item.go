package domain

// ItemRef identifies a GitHub pull request or issue opened by tailfix.
type ItemRef struct {
	Number  int
	URL     string
	IsPR    bool
	HeadSHA string // PRs only: the head commit when tailfix opened or reused the PR
}
