package detect_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/signature"
	"github.com/MarioCroSite/tailfix/internal/usecases/detect"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)

func newDetector() *detect.Detector {
	return detect.New(detect.Config{Window: 5 * time.Minute, CollectFor: 30 * time.Second, MaxEvents: 20})
}

func sig(name string) signature.Signature {
	return signature.Signature{Key: name + "0000000000000000"[len(name):], Short: (name + "000000")[:6], Slug: "slug-" + name,
		ErrorType: "NullPointerException", File: "src/" + name + ".java", Function: name + ".run"}
}

func event(at time.Time, msg string) domain.LogEvent {
	return domain.LogEvent{Timestamp: at, Level: "error", Service: "svc", Message: msg}
}

func key(s signature.Signature) detect.Key { return detect.Key{Repo: "o/r", Signature: s.Key} }

func TestFiresAfterCollectDelay(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "boom"), t0)
	assert.Empty(t, d.Due(t0.Add(29*time.Second)))
	incs := d.Due(t0.Add(30 * time.Second))
	require.Len(t, incs, 1)
	inc := incs[0]
	assert.Equal(t, s.Key, inc.Signature)
	assert.Equal(t, s.Short, inc.SignatureShort)
	assert.Equal(t, s.Slug, inc.Slug)
	assert.Equal(t, "o/r", inc.Repo)
	assert.Equal(t, "svc", inc.Service)
	assert.Equal(t, "src/a.java:a.run", inc.Location)
	assert.Equal(t, "NullPointerException", inc.ErrorType)
	assert.Equal(t, 1, inc.Occurrences)
	assert.Equal(t, "boom", inc.Pattern)
	assert.Equal(t, "1 occurrences of NullPointerException in svc", inc.Summary)
}

// A log shipper may deliver an error late, one entry per read. The rest of the
// burst must still be collected.
func TestCollectDelayStartsWhenTheErrorArrives(t *testing.T) {
	d := newDetector()
	s := sig("a")
	arrived := t0.Add(33 * time.Second)
	d.Add(key(s), 1, s, event(t0, "x"), arrived)
	assert.Empty(t, d.Due(arrived))
	d.Add(key(s), 1, s, event(t0.Add(2*time.Second), "x"), arrived.Add(10*time.Second))
	assert.Empty(t, d.Due(arrived.Add(29*time.Second)))
	incs := d.Due(arrived.Add(30 * time.Second))
	require.Len(t, incs, 1)
	assert.Equal(t, 2, incs[0].Occurrences)
}

func TestMinOccurrences(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 3, s, event(t0, "x"), t0)
	d.Add(key(s), 3, s, event(t0.Add(time.Second), "x"), t0.Add(time.Second))
	assert.Empty(t, d.Due(t0.Add(time.Hour/60)))
	d.Add(key(s), 3, s, event(t0.Add(2*time.Second), "x"), t0.Add(2*time.Second))
	assert.Empty(t, d.Due(t0.Add(31*time.Second)))
	assert.Len(t, d.Due(t0.Add(32*time.Second)), 1)
}

func TestSignaturesSeparated(t *testing.T) {
	d := newDetector()
	a, b := sig("a"), sig("b")
	d.Add(key(a), 1, a, event(t0, "a1"), t0)
	d.Add(key(b), 1, b, event(t0, "b1"), t0)
	d.Add(key(a), 1, a, event(t0.Add(time.Second), "a2"), t0.Add(time.Second))
	incs := d.Due(t0.Add(time.Minute))
	require.Len(t, incs, 2)
	for _, inc := range incs {
		for _, e := range inc.Events {
			assert.Equal(t, inc.Slug[len("slug-"):], e.Message[:1])
		}
	}
}

func TestHeldUntilRelease(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	require.Len(t, d.Due(t0.Add(30*time.Second)), 1)
	d.Add(key(s), 1, s, event(t0.Add(40*time.Second), "x"), t0.Add(40*time.Second))
	assert.Empty(t, d.Due(t0.Add(2*time.Minute)), "held while the pipeline runs")

	d.Release(key(s), time.Time{})
	d.Add(key(s), 1, s, event(t0.Add(3*time.Minute), "x"), t0.Add(3*time.Minute))
	assert.Len(t, d.Due(t0.Add(3*time.Minute+30*time.Second)), 1)
}

func TestReleaseSuppressesUntil(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	require.Len(t, d.Due(t0.Add(30*time.Second)), 1)
	d.Release(key(s), t0.Add(5*time.Minute))

	d.Add(key(s), 1, s, event(t0.Add(time.Minute), "x"), t0.Add(time.Minute))
	assert.Empty(t, d.Due(t0.Add(2*time.Minute)))
	d.Add(key(s), 1, s, event(t0.Add(6*time.Minute), "x"), t0.Add(6*time.Minute))
	assert.Empty(t, d.Due(t0.Add(6*time.Minute+29*time.Second)))
	assert.Len(t, d.Due(t0.Add(6*time.Minute+30*time.Second)), 1)
}

func TestOccurrencesCountedWhileHeld(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	require.Len(t, d.Due(t0.Add(30*time.Second)), 1)
	for i := range 4 {
		d.Add(key(s), 1, s, event(t0.Add(time.Duration(40+i)*time.Second), "x"), t0.Add(time.Duration(40+i)*time.Second))
	}
	d.Release(key(s), time.Time{})
	d.Add(key(s), 1, s, event(t0.Add(2*time.Minute), "x"), t0.Add(2*time.Minute))
	incs := d.Due(t0.Add(3 * time.Minute))
	require.Len(t, incs, 1)
	assert.Equal(t, 5, incs[0].Occurrences)
}

func TestMaxEvents(t *testing.T) {
	d := newDetector()
	s := sig("a")
	for i := range 25 {
		d.Add(key(s), 1, s, event(t0.Add(time.Duration(i)*time.Second), fmt.Sprintf("e%02d", i)), t0.Add(time.Duration(i)*time.Second))
	}
	incs := d.Due(t0.Add(time.Minute))
	require.Len(t, incs, 1)
	require.Len(t, incs[0].Events, 20)
	assert.Equal(t, "e24", incs[0].Events[19].Message)
	assert.Equal(t, "e24", incs[0].Pattern)
	assert.Equal(t, 25, incs[0].Occurrences)
}

func TestIdleKeysEvicted(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	require.Len(t, d.Due(t0.Add(30*time.Second)), 1)
	d.Release(key(s), time.Time{})
	d.Due(t0.Add(6 * time.Minute))
	assert.Equal(t, 0, d.Len())
}

func TestHeldKeysNotEvicted(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	require.Len(t, d.Due(t0.Add(30*time.Second)), 1)
	d.Due(t0.Add(time.Hour))
	assert.Equal(t, 1, d.Len(), "a running pipeline keeps its key")
}

func TestIncidentIDFormat(t *testing.T) {
	d := newDetector()
	s := sig("a")
	d.Add(key(s), 1, s, event(t0, "x"), t0)
	now := t0.Add(30 * time.Second)
	incs := d.Due(now)
	require.Len(t, incs, 1)
	assert.Equal(t, s.Short+"-"+now.UTC().Format("20060102-1504"), incs[0].ID)
}
