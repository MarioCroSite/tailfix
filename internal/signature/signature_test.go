package signature_test

import (
	"strings"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/signature"

	"github.com/stretchr/testify/assert"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"user 4812 not found (req=9f3a2c1d-1b2c-4d5e-8f90-123456789abc)": "user <*> not found (req=<*>)",
		"at 2026-10-25T21:03:11.482Z failed":                             "at <*> failed",
		"connect to 10.0.0.5:5432 refused":                               "connect to <*> refused",
		"mail to jane.doe@example.com bounced":                           "mail to <*> bounced",
		"bad pointer 0xdeadbeef":                                         "bad pointer <*>",
		"object a1b2c3d4e5 missing":                                      "object <*> missing",
		"took 15ms":                                                      "took <*>",
		"took 2.75s":                                                     "took <*>",
		"took 1h2m3.5s, 40% of 1.5GB":                                    "took <*>, <*>% of <*>",
		"took 15µs":                                                      "took <*>",
		"order ORD-12ab on http2":                                        "order ORD-<*> on http2",
		"key 'abc' and \"def\" missing":                                  "key <*> and <*> missing",
	}
	for in, want := range cases {
		assert.Equal(t, want, signature.Normalize(in), in)
	}
}

const npeUser = "java.lang.NullPointerException: user 42 is null\n" +
	"\tat com.acme.user.UserService.findByUser(UserService.java:42)\n" +
	"\tat com.acme.api.UserController.get(UserController.java:17)"

var javaIndex = repomap.NewIndex([]string{
	"src/main/java/com/acme/user/UserService.java",
	"src/main/java/com/acme/api/UserController.java",
	"src/main/java/com/acme/order/OrderService.java",
}, false)

func TestComputeSameErrorDifferentIDs(t *testing.T) {
	a := signature.Compute("svc", npeUser, javaIndex)
	b := signature.Compute("svc", strings.Replace(npeUser, "user 42", "user 977", 1), javaIndex)
	assert.Equal(t, a.Key, b.Key)
}

func TestComputeSameTypeDifferentPlace(t *testing.T) {
	other := "java.lang.NullPointerException: x\n\tat com.acme.order.OrderService.checkout(OrderService.java:9)"
	assert.NotEqual(t, signature.Compute("svc", npeUser, javaIndex).Key, signature.Compute("svc", other, javaIndex).Key)
}

func TestComputeLineChangeSameKey(t *testing.T) {
	moved := strings.Replace(npeUser, "UserService.java:42", "UserService.java:57", 1)
	assert.Equal(t, signature.Compute("svc", npeUser, javaIndex).Key, signature.Compute("svc", moved, javaIndex).Key)
}

func TestComputeSkipsFrameworkFrames(t *testing.T) {
	msg := "org.springframework.web.util.NestedServletException: Request processing failed\n" +
		"\tat org.springframework.web.servlet.FrameworkServlet.processRequest(FrameworkServlet.java:1014)\n" +
		"Caused by: java.lang.IllegalStateException: boom\n" +
		"\tat com.fasterxml.jackson.databind.ObjectMapper.readValue(ObjectMapper.java:3)\n" +
		"\tat com.acme.order.OrderService.place(OrderService.java:88)"
	s := signature.Compute("svc", msg, javaIndex)
	assert.Equal(t, "src/main/java/com/acme/order/OrderService.java", s.File)
	assert.Equal(t, "OrderService.place", s.Function)
	assert.Equal(t, "IllegalStateException", s.ErrorType)
	assert.Equal(t, []string{"src/main/java/com/acme/order/OrderService.java"}, s.Frames)
}

func TestComputeServiceIsolates(t *testing.T) {
	assert.NotEqual(t, signature.Compute("a", npeUser, javaIndex).Key, signature.Compute("b", npeUser, javaIndex).Key)
}

func TestComputeNoFrame(t *testing.T) {
	a := signature.Compute("svc", "ERROR db: connection refused to 10.0.0.5:5432", nil)
	b := signature.Compute("svc", "ERROR db: connection refused to 10.0.0.9:5432", nil)
	assert.Equal(t, "db-connection-refused-to", a.Slug)
	assert.Equal(t, a.Key, b.Key)
	assert.Empty(t, a.File)
}

func TestSlug(t *testing.T) {
	node := "TypeError: x\n    at addItem (/app/src/cart.ts:12:5)"
	py := "Traceback (most recent call last):\n  File \"/app/billing/charge.py\", line 31, in charge\nKeyError: 'x'"
	goPanic := "panic: runtime error: invalid memory address or nil pointer dereference\n\ngoroutine 1 [running]:\n" +
		"main.(*Handler).ServeHTTP(0x0)\n\t/app/internal/http/handler.go:42 +0x1d"
	ix := repomap.NewIndex([]string{"src/cart.ts", "billing/charge.py", "internal/http/handler.go"}, false)

	assert.Equal(t, "nullpointer-userservice-findbyuser", signature.Compute("s", npeUser, javaIndex).Slug)
	assert.Equal(t, "typeerror-cart-additem", signature.Compute("s", node, ix).Slug)
	assert.Equal(t, "keyerror-charge", signature.Compute("s", py, ix).Slug)
	assert.Equal(t, "nilpointer-handler-servehttp", signature.Compute("s", goPanic, ix).Slug)

	long := "java.lang.IllegalStateException\n\tat com.acme.user.UserService." + strings.Repeat("veryLongMethodName", 7) + "(UserService.java:1)"
	assert.LessOrEqual(t, len(signature.Compute("s", long, javaIndex).Slug), 40)
	assert.NotRegexp(t, `-$`, signature.Compute("s", long, javaIndex).Slug)
}

func TestKeyFormat(t *testing.T) {
	s := signature.Compute("svc", npeUser, javaIndex)
	assert.Regexp(t, `^[0-9a-f]{16}$`, s.Key)
	assert.Equal(t, s.Key[:6], s.Short)
}

func TestIncidentID(t *testing.T) {
	s := signature.Compute("svc", npeUser, javaIndex)
	fired := time.Date(2026, 10, 25, 21, 3, 59, 0, time.FixedZone("CEST", 2*3600))
	assert.Equal(t, s.Short+"-20261025-1903", signature.IncidentID(s, fired))
}
