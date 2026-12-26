package ghtext_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/ghtext"

	"github.com/stretchr/testify/assert"
)

func TestNeutralizeMentions(t *testing.T) {
	const z = "\u200b"
	cases := map[string]string{
		"add @Transactional here":          "add @" + z + "Transactional here",
		"@acme/team (@bob)":                "@" + z + "acme/team (@" + z + "bob)",
		"mail a@b.com":                     "mail a@b.com",
		"use `@Transactional` or @Lock":    "use `@Transactional` or @" + z + "Lock",
		"~~~\n@Inject\n~~~\n@bob":          "~~~\n@Inject\n~~~\n@" + z + "bob",
		"```java\n~~~\n@Inject\n```\n@bob": "```java\n~~~\n@Inject\n```\n@" + z + "bob",
		"````\n```\n@Inject\n````\n@bob":   "````\n```\n@Inject\n````\n@" + z + "bob",
		"nothing @ all":                    "nothing @ all",
		"```x``` inline\n@bob":             "```x``` inline\n@" + z + "bob",
	}
	for in, want := range cases {
		got := ghtext.NeutralizeMentions(in)
		assert.Equal(t, want, got)
		assert.Equal(t, want, ghtext.NeutralizeMentions(got), "idempotent")
	}
}
