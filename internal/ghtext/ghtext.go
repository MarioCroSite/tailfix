// Package ghtext prepares generated text for publication on GitHub.
package ghtext

import (
	"regexp"
	"strings"
)

var (
	fenceRe    = regexp.MustCompile("^\\s*(`{3,}|~{3,})([^`]*)$")
	codeSpanRe = regexp.MustCompile("`+[^`]+`+")
	mentionRe  = regexp.MustCompile(`(^|[^\w/.])@([A-Za-z0-9])`)
)

// NeutralizeMentions keeps GitHub from notifying a user or team because
// generated text contains @word, such as the annotation @Transactional, by
// putting a zero-width space after the @. Code is left alone: GitHub ignores
// mentions there and it must stay copyable.
func NeutralizeMentions(md string) string {
	lines := strings.Split(md, "\n")
	fence := "" // the marker that opened the current code block
	for i, line := range lines {
		if m := fenceRe.FindStringSubmatch(line); m != nil {
			switch {
			case fence == "":
				fence = m[1]
			case strings.HasPrefix(m[1], fence) && strings.TrimSpace(line) == m[1]:
				fence = ""
			}
			continue
		}
		if fence == "" {
			lines[i] = neutralizeLine(line)
		}
	}
	return strings.Join(lines, "\n")
}

func neutralizeLine(line string) string {
	var sb strings.Builder
	last := 0
	for _, span := range codeSpanRe.FindAllStringIndex(line, -1) {
		sb.WriteString(mentionRe.ReplaceAllString(line[last:span[0]], "$1@\u200b$2"))
		sb.WriteString(line[span[0]:span[1]])
		last = span[1]
	}
	sb.WriteString(mentionRe.ReplaceAllString(line[last:], "$1@\u200b$2"))
	return sb.String()
}
