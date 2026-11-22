package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayedTicketsStayOutOfTheAccessLog(t *testing.T) {
	require.Equal(t, "/relay/w_1/v1/f/[ticket]", redactRelayPath("/relay/w_1/v1/f/eyJ.sig"))
	require.Equal(t, "/relay/w_1/v1/file/[ticket]/3", redactRelayPath("/relay/w_1/v1/file/eyJ.sig/3"))
	require.Equal(t, "/relay/w_1/[redacted]", redactRelayPath("/relay/w_1/x/eyJ.sig"))
	require.Equal(t, "/api/rooms/r1", redactRelayPath("/api/rooms/r1"))
}
