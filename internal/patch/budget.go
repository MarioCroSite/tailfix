package patch

// Source sent to the LLM is billed on every call, so one prompt gets a bounded
// amount. Files are taken whole or not at all: edits must match exact text.
const (
	MaxFileBytes  = 128 << 10
	MaxTotalBytes = 384 << 10
)

// Budget tracks the source bytes of one prompt. The zero value is ready to use.
type Budget struct{ used int }

// Take reports whether content still fits, and if so counts it.
func (b *Budget) Take(content string) bool {
	if len(content) > MaxFileBytes || b.used+len(content) > MaxTotalBytes {
		return false
	}
	b.used += len(content)
	return true
}
