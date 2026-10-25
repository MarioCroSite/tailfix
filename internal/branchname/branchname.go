// Package branchname renders tailfix branch names from team-configurable
// templates such as "{prefix}/{team}-{signature}-{slug}".
package branchname

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxLen = 100

var (
	varRe      = regexp.MustCompile(`\{[^{}]*\}`)
	teamRe     = regexp.MustCompile(`^[A-Z0-9-]+$`)
	serviceRe  = regexp.MustCompile(`[^a-z0-9-]+`)
	knownVars  = map[string]bool{"{prefix}": true, "{team}": true, "{signature}": true, "{slug}": true, "{service}": true, "{date}": true}
	badRefChar = regexp.MustCompile(`[\s~^:?*\[\\\x00-\x1f\x7f]`)
)

// Vars are the values a template may reference.
type Vars struct {
	Prefix, Team, Signature, Slug, Service string
	Date                                   time.Time
}

// Template is a parsed, validated branch-name template.
type Template struct{ raw string }

// Parse validates that tmpl references {signature} and only known variables.
func Parse(tmpl string) (Template, error) {
	if !strings.Contains(tmpl, "{signature}") {
		return Template{}, fmt.Errorf("branch template %q must contain {signature}", tmpl)
	}
	for _, v := range varRe.FindAllString(tmpl, -1) {
		if !knownVars[v] {
			return Template{}, fmt.Errorf("branch template %q uses unknown variable %s", tmpl, v)
		}
	}
	return Template{raw: tmpl}, nil
}

// String returns the template text.
func (t Template) String() string { return t.raw }

// Render fills in v; attempt > 1 appends "-<attempt>". The result must be a
// valid Git ref name of at most 100 characters.
func (t Template) Render(v Vars, attempt int) (string, error) {
	r := strings.NewReplacer(
		"{prefix}", v.Prefix,
		"{team}", v.Team,
		"{signature}", v.Signature,
		"{slug}", v.Slug,
		"{service}", sanitizeService(v.Service),
		"{date}", v.Date.UTC().Format("20060102"),
	)
	name := r.Replace(t.raw)
	if attempt > 1 {
		name += "-" + strconv.Itoa(attempt)
	}
	if err := checkRef(name); err != nil {
		return "", fmt.Errorf("branch name %q: %w", name, err)
	}
	return name, nil
}

// ValidateTeam checks a team code such as "PAY".
func ValidateTeam(team string) error {
	if !teamRe.MatchString(team) {
		return fmt.Errorf("team %q must match ^[A-Z0-9-]+$", team)
	}
	return nil
}

func sanitizeService(s string) string {
	s = strings.Trim(serviceRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// checkRef applies git check-ref-format rules relevant to branch names.
func checkRef(name string) error {
	switch {
	case name == "":
		return errors.New("empty")
	case len(name) > maxLen:
		return fmt.Errorf("longer than %d characters", maxLen)
	case badRefChar.MatchString(name):
		return errors.New("contains a space or one of ~^:?*[\\")
	case strings.Contains(name, ".."), strings.Contains(name, "@{"), strings.Contains(name, "//"):
		return errors.New(`contains "..", "@{" or "//"`)
	case strings.HasPrefix(name, "-"), strings.HasPrefix(name, "/"), strings.HasSuffix(name, "/"),
		strings.HasSuffix(name, "."), strings.HasSuffix(name, ".lock"):
		return errors.New("starts with - or /, or ends with /, . or .lock")
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("a path component starts with . or ends with .lock")
		}
	}
	return nil
}
