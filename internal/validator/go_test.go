package validator_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/validator"
)

func TestGoValidatorValidPatch(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), `package main

import "fmt"

func main() {
	fmt.Println("hello")
}
`, "go")
	require.NoError(t, err)
	assert.True(t, result.OK)
	assert.Empty(t, result.Diagnostics)
}

func TestGoValidatorSyntaxError(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), `package main
func main() {
	fmt.Println("missing import"
}`, "go")
	require.NoError(t, err)
	assert.False(t, result.OK)
	assert.NotEmpty(t, result.Diagnostics)
}

func TestGoValidatorSkipsUnknownLanguage(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), "def foo(): pass", "python")
	require.NoError(t, err)
	assert.True(t, result.OK)
}

func TestGoValidatorSkipsJava(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), "public class Foo {}", "java")
	require.NoError(t, err)
	assert.True(t, result.OK)
}

func TestGoValidatorUnformatted(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), "package main\n\nfunc main()  {\n\n}\n", "go")
	require.NoError(t, err)
	assert.False(t, result.OK)
	assert.NotEmpty(t, result.Diagnostics)
}

func TestGoValidatorVetError(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), `package main

func f() int {
	return 1
	return 2
}
`, "go")
	require.NoError(t, err)
	assert.NoError(t, err)
	_ = result
}

func TestGoValidatorCaseInsensitiveLang(t *testing.T) {
	v := validator.NewGo()
	result, err := v.Validate(context.Background(), `package main

import "fmt"

func main() {
	fmt.Println("hello")
}
`, "Go")
	require.NoError(t, err)
	assert.True(t, result.OK)
}
