package modelcontext

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamDecoderExpandsHandlesSplitAtAnyByte(t *testing.T) {
	registry := NewRegistry(false)
	registry.RegisterKnowledgeBase("kb-real")
	registry.RegisterWeb("https://example.com/a", "")
	text := "undo: kb://1 then url://1; doc text ends with k"
	want := "undo: weknora://kb/kb-real then https://example.com/a; doc text ends with k"
	for split := 1; split < len(text); split++ {
		decoder := registry.StreamDecoder()
		got := decoder.Feed(text[:split]) + decoder.Feed(text[split:]) + decoder.Flush()
		require.Equal(t, want, got, "split at %d", split)
	}
	decoder := registry.StreamDecoder()
	var got string
	for _, char := range text {
		got += decoder.Feed(string(char))
	}
	require.Equal(t, want, got+decoder.Flush())

	// A stream that ends inside a scheme prefix keeps the ordinary text.
	decoder = registry.StreamDecoder()
	require.Equal(t, "see kb:/", decoder.Feed("see kb:/")+decoder.Flush())
}

// An instruction written in one request keeps pointing at the same sources
// when a later request reads it, even though both number handles from 1.
func mustJSON(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}
