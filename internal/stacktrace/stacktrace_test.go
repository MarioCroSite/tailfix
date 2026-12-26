package stacktrace_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/stacktrace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseJava(t *testing.T) {
	tr := stacktrace.Parse("java.lang.NullPointerException: x\n" +
		"\tat com.acme.user.UserService.findByUser(UserService.java:42)\n" +
		"\tat com.acme.api.UserController.get(UserController.java:17)\n" +
		"\tat sun.reflect.NativeMethodAccessorImpl.invoke0(Native Method)")
	assert.Equal(t, "NullPointerException", tr.ErrorType)
	require.Len(t, tr.Frames, 2)
	assert.Equal(t, stacktrace.Frame{File: "com/acme/user/UserService.java", Function: "UserService.findByUser", Line: 42}, tr.Frames[0])
	assert.Equal(t, "com/acme/api/UserController.java", tr.Frames[1].File)
}

func TestParseJavaCausedByRootCause(t *testing.T) {
	tr := stacktrace.Parse("2026-10-25 ERROR 1 --- [x] o.a.c.c.C.[dispatcherServlet] : Servlet.service() failed\n" +
		"org.springframework.web.util.NestedServletException: Request processing failed\n" +
		"\tat org.springframework.web.servlet.FrameworkServlet.processRequest(FrameworkServlet.java:1014)\n" +
		"\tat javax.servlet.http.HttpServlet.service(HttpServlet.java:665)\n" +
		"Caused by: java.lang.IllegalStateException: boom\n" +
		"\tat com.acme.order.OrderService.place(OrderService.java:88)\n" +
		"\tat com.acme.order.OrderController.post(OrderController.java:21)\n" +
		"\t... 40 more")
	assert.Equal(t, "IllegalStateException", tr.ErrorType)
	require.NotEmpty(t, tr.Frames)
	assert.Equal(t, "com/acme/order/OrderService.java", tr.Frames[0].File)
	assert.Equal(t, "OrderService.place", tr.Frames[0].Function)
	assert.Len(t, tr.Frames, 4, "root-cause frames first, then outer frames")
	assert.Equal(t, "org/springframework/web/servlet/FrameworkServlet.java", tr.Frames[2].File)
}

func TestParseJavaInnerClassAndLambda(t *testing.T) {
	tr := stacktrace.Parse("java.lang.RuntimeException\n" +
		"\tat com.acme.Outer$Inner.run(Outer.java:5)\n" +
		"\tat com.acme.Svc.lambda$handle$0(Svc.java:9)")
	require.Len(t, tr.Frames, 2)
	assert.Equal(t, stacktrace.Frame{File: "com/acme/Outer.java", Function: "Outer$Inner.run", Line: 5}, tr.Frames[0])
	assert.Equal(t, "Svc.lambda$handle$0", tr.Frames[1].Function)
	assert.Equal(t, "RuntimeException", tr.ErrorType)
}

func TestParseKotlin(t *testing.T) {
	tr := stacktrace.Parse("java.lang.IllegalStateException: x\n" +
		"\tat com.acme.orders.OrderRepo.save(OrderRepo.kt:12)\n" +
		"\tat com.acme.orders.UtilsKt.helper(Utils.kt:3)")
	require.Len(t, tr.Frames, 2)
	assert.Equal(t, "com/acme/orders/OrderRepo.kt", tr.Frames[0].File)
	assert.Equal(t, "com/acme/orders/Utils.kt", tr.Frames[1].File)
	assert.Equal(t, "UtilsKt.helper", tr.Frames[1].Function)
}

func TestParseNode(t *testing.T) {
	tr := stacktrace.Parse("TypeError: Cannot read properties of undefined (reading 'id')\n" +
		"    at addItem (/app/src/cart.ts:12:5)\n" +
		"    at async handler (/app/src/api.ts:8:3)\n" +
		"    at /app/dist/x.js:3:9\n" +
		"    at Module._compile (node:internal/modules/cjs/loader:1256:14)\n" +
		"    at file:///app/src/esm.mjs:4:1")
	assert.Equal(t, "TypeError", tr.ErrorType)
	assert.Equal(t, []stacktrace.Frame{
		{File: "/app/src/cart.ts", Function: "addItem", Line: 12},
		{File: "/app/src/api.ts", Function: "handler", Line: 8},
		{File: "/app/dist/x.js", Function: "", Line: 3},
		{File: "/app/src/esm.mjs", Function: "", Line: 4},
	}, tr.Frames)
}

func TestParsePython(t *testing.T) {
	tr := stacktrace.Parse("Traceback (most recent call last):\n" +
		"  File \"/app/billing/api.py\", line 10, in post\n" +
		"    charge(x)\n" +
		"  File \"/app/billing/charge.py\", line 31, in charge\n" +
		"    d['x']\n" +
		"KeyError: 'x'")
	assert.Equal(t, "KeyError", tr.ErrorType)
	assert.Equal(t, []stacktrace.Frame{
		{File: "/app/billing/charge.py", Function: "charge", Line: 31},
		{File: "/app/billing/api.py", Function: "post", Line: 10},
	}, tr.Frames, "innermost frame first")

	tr = stacktrace.Parse("ERROR:root:failed\nTraceback (most recent call last):\n" +
		"  File \"/app/x.py\", line 1, in f\n" +
		"requests.exceptions.ConnectionError: HTTPSConnectionPool(host='x')")
	assert.Equal(t, "ConnectionError", tr.ErrorType)
}

func TestParseGoPanic(t *testing.T) {
	tr := stacktrace.Parse("panic: runtime error: invalid memory address or nil pointer dereference\n" +
		"[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x1]\n" +
		"\n" +
		"goroutine 1 [running]:\n" +
		"main.(*Handler).ServeHTTP(0x0, {0x0, 0x0})\n" +
		"\t/app/internal/http/handler.go:42 +0x1d\n" +
		"net/http.serverHandler.ServeHTTP({0x1})\n" +
		"\t/usr/local/go/src/net/http/server.go:2936 +0x2")
	assert.Equal(t, "nil pointer dereference", tr.ErrorType)
	require.Len(t, tr.Frames, 2)
	assert.Equal(t, stacktrace.Frame{File: "/app/internal/http/handler.go", Function: "(*Handler).ServeHTTP", Line: 42}, tr.Frames[0])
	assert.Equal(t, "serverHandler.ServeHTTP", tr.Frames[1].Function)

	assert.Equal(t, "index out of range", stacktrace.Parse("panic: runtime error: index out of range [5] with length 3\n\ngoroutine 1 [running]:").ErrorType)
	assert.Equal(t, "panic", stacktrace.Parse("panic: something custom\n\ngoroutine 1 [running]:").ErrorType)
}

func TestParseNoTrace(t *testing.T) {
	tr := stacktrace.Parse("ERROR db: connection refused")
	assert.Empty(t, tr.ErrorType)
	assert.Empty(t, tr.Frames)

	tr = stacktrace.Parse("ERROR com.acme.X - java.sql.SQLException: timeout")
	assert.Equal(t, "SQLException", tr.ErrorType)
	assert.Empty(t, tr.Frames)
}

const goStack = "goroutine 7 [running]:\n" +
	"net/http.(*conn).serve.func1()\n\t/usr/local/go/src/net/http/server.go:1947 +0xbe\n" +
	"main.(*H).Get(0x0)\n\t/app/internal/api/h.go:42 +0x1d"

func TestParseRecoveredGoPanics(t *testing.T) {
	want := stacktrace.Frame{File: "/app/internal/api/h.go", Function: "(*H).Get", Line: 42}
	for msg, errType := range map[string]string{
		"2026/12/26 10:00:00 http: panic serving 10.0.0.1:5555: runtime error: invalid memory address or nil pointer dereference\n" + goStack: "nil pointer dereference",
		"ERROR panic recovered: runtime error: index out of range [5] with length 3\n" + goStack:                                              "index out of range",
		"ERROR request failed\n" + goStack: "",
	} {
		tr := stacktrace.Parse(msg)
		assert.Equal(t, errType, tr.ErrorType, msg)
		require.Len(t, tr.Frames, 2, msg)
		assert.Equal(t, want, tr.Frames[1])
	}
}

func TestParseZapStacktrace(t *testing.T) {
	tr := stacktrace.Parse("boom\nmain.(*H).Get\n\t/app/internal/api/h.go:42\nmain.main\n\t/app/main.go:9")
	assert.Equal(t, []stacktrace.Frame{
		{File: "/app/internal/api/h.go", Function: "(*H).Get", Line: 42},
		{File: "/app/main.go", Function: "main", Line: 9},
	}, tr.Frames)
}

func TestParseNodeErrorAfterLevel(t *testing.T) {
	assert.Equal(t, "TypeError", stacktrace.Parse("ERROR TypeError: x is undefined\n    at add (/app/src/cart.ts:1:2)").ErrorType)
}

// The recovery middleware that logs the stack is above the panic; the code
// that panicked is below it.
func TestParseGoSkipsTheRecoveryHandler(t *testing.T) {
	want := []stacktrace.Frame{{File: "/app/internal/api/h.go", Function: "(*H).Get", Line: 42}}
	debugStack := "ERROR panic recovered: boom\ngoroutine 7 [running]:\n" +
		"runtime/debug.Stack()\n\t/usr/local/go/src/runtime/debug/stack.go:26 +0x5e\n" +
		"main.recoverer.func1()\n\t/app/internal/mw/recover.go:12 +0x3c\n" +
		"panic({0x1, 0x2})\n\t/usr/local/go/src/runtime/panic.go:785 +0x132\n" +
		"main.(*H).Get(0x0)\n\t/app/internal/api/h.go:42 +0x1d"
	assert.Equal(t, want, stacktrace.Parse(debugStack).Frames)

	zap := "panic recovered\nmain.recoverer.func1\n\t/app/internal/mw/recover.go:12\n" +
		"runtime.gopanic\n\truntime/panic.go:785\nruntime.sigpanic\n\truntime/signal_unix.go:917\n" +
		"main.(*H).Get\n\t/app/internal/api/h.go:42"
	assert.Equal(t, want, stacktrace.Parse(zap).Frames)
}
