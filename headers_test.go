package venom

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMergeHeaders(t *testing.T) {
	assert.Nil(t, mergeHeaders(nil, nil))

	merged := mergeHeaders(
		map[string]string{"x-run": "global", "X-Only-Global": "g"},
		map[string]string{"X-Run": "suite", "baggage": "b"},
	)
	assert.Equal(t, map[string]string{
		"X-Run":         "suite", // the testsuite wins, whatever the case of the name
		"X-Only-Global": "g",
		"Baggage":       "b",
	}, merged)
}

func TestHeadersFromCtx(t *testing.T) {
	assert.Nil(t, HeadersFromCtx(context.Background()))

	ctx := context.WithValue(context.Background(), ContextKey("headers"), map[string]string{"X-A": "a"})
	assert.Equal(t, map[string]string{"X-A": "a"}, HeadersFromCtx(ctx))
}
