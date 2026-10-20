package stacktrace_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"tailfix/internal/stacktrace"
)

func TestParseJavaStacktrace(t *testing.T) {
	msg := `java.lang.NullPointerException: Cannot invoke method toString() on null object
	at com.example.service.UserService.processUser(UserService.java:42)
	at com.example.controller.UserController.getUser(UserController.java:17)
	at sun.reflect.NativeMethodAccessorImpl.invoke0(Native Method)`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 2)
	assert.Equal(t, "src/main/java/com/example/service/UserService.java", frames[0].File)
	assert.Equal(t, 42, frames[0].Line)
	assert.Equal(t, "src/main/java/com/example/controller/UserController.java", frames[1].File)
	assert.Equal(t, 17, frames[1].Line)
}

func TestParseTypeScriptStacktrace(t *testing.T) {
	msg := `TypeError: Cannot read properties of undefined (reading 'id')
    at Object.<anonymous> (/app/src/services/UserService.ts:42:15)
    at Module._compile (/app/node_modules/ts-node/dist/index.js:439:23)
    at Object.Module._extensions..js (/app/node_modules/ts-node/dist/index.js:442:10)`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 1) // node_modules filtered
	assert.Equal(t, "src/services/UserService.ts", frames[0].File)
	assert.Equal(t, 42, frames[0].Line)
}

func TestParsePythonTraceback(t *testing.T) {
	msg := `Traceback (most recent call last):
  File "src/services/user_service.py", line 42, in get_user
  File "src/db/repository.py", line 17, in find_by_id
  File "/usr/lib/python3.11/site-packages/sqlalchemy/orm/query.py", line 5, in all`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 2) // site-packages filtered
	assert.Equal(t, "src/services/user_service.py", frames[0].File)
	assert.Equal(t, 42, frames[0].Line)
	assert.Equal(t, "src/db/repository.py", frames[1].File)
	assert.Equal(t, 17, frames[1].Line)
}

func TestParseGoStacktrace(t *testing.T) {
	msg := `goroutine 1 [running]:
main.handler(...)
	src/handlers/user.go:42 +0x68
src/middleware/auth.go:17 +0x1a4
net/http/server.go:3086 +0x5`

	frames := stacktrace.Parse(msg)
	assert.GreaterOrEqual(t, len(frames), 2)
	assert.Equal(t, "src/handlers/user.go", frames[0].File)
	assert.Equal(t, 42, frames[0].Line)
	assert.Equal(t, "src/middleware/auth.go", frames[1].File)
	assert.Equal(t, 17, frames[1].Line)
}

func TestParseKotlinStacktrace(t *testing.T) {
	msg := `kotlin.NullPointerException
	at com.example.service.PaymentService.process(PaymentService.kt:55)
	at com.example.controller.PaymentController.pay(PaymentController.kt:22)`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 2)
	assert.Equal(t, "src/main/kotlin/com/example/service/PaymentService.kt", frames[0].File)
	assert.Equal(t, 55, frames[0].Line)
}

func TestParseDeduplicatesFrames(t *testing.T) {
	msg := `java.lang.NullPointerException
	at com.example.Service.method(Service.java:10)
	at com.example.Service.method(Service.java:10)
	at com.example.Service.other(Service.java:20)`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 2)
	assert.Equal(t, "src/main/java/com/example/Service.java", frames[0].File)
	assert.Equal(t, 10, frames[0].Line)
}

func TestParseCapsAtThreeFrames(t *testing.T) {
	msg := `java.lang.RuntimeException
	at com.example.A.a(A.java:1)
	at com.example.B.b(B.java:2)
	at com.example.C.c(C.java:3)
	at com.example.D.d(D.java:4)`

	frames := stacktrace.Parse(msg)
	assert.Len(t, frames, 3)
}

func TestParseEmptyMessage(t *testing.T) {
	assert.Empty(t, stacktrace.Parse(""))
}

func TestParseNoStacktrace(t *testing.T) {
	assert.Empty(t, stacktrace.Parse("user alice logged in successfully"))
}
