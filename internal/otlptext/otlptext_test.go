package otlptext

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTextThatIsNotUTF8(t *testing.T) {
	for _, s := range []string{"", "plain", "caf\u00e9", "\x00", "\uFFFD"} {
		require.Equal(t, s, Value(s).GetStringValue())
		require.Empty(t, Value(s).GetBytesValue())
		require.Equal(t, s, Valid(s))
	}
	for _, s := range []string{"caf\xe9", "\xff\xfe\x00", "\xed\xa0\x80"} {
		require.Equal(t, []byte(s), Value(s).GetBytesValue())
	}
	require.Equal(t, "caf\uFFFD", Valid("caf\xe9"))
}

func TestValidTextIsNotCopied(t *testing.T) {
	s := "a line of text"
	require.Zero(t, testing.AllocsPerRun(100, func() { s = Valid(s) }))
}
