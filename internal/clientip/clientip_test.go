package clientip

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrefix(t *testing.T) {
	tests := []struct {
		name   string
		ip     string
		v4, v6 int
		want   string
	}{
		{"IPv4 na /24", "203.0.113.77", 24, 48, "203.0.113.0/24"},
		{"IPv6 na /48", "2001:db8:1:2:3:4:5:6", 24, 48, "2001:db8:1::/48"},
		{"IPv4 mapeado em IPv6 conta como IPv4", "::ffff:203.0.113.77", 24, 48, "203.0.113.0/24"},
		{"lixo não vira prefixo", "não-é-ip", 24, 48, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, Prefix(tt.ip, tt.v4, tt.v6))
		})
	}
}

func TestSubscriberJoinsAnIPv6LineIntoItsSlash64(t *testing.T) {
	require.Equal(t, Subscriber("2001:db8::1"), Subscriber("2001:db8::ffff:2"))
	require.NotEqual(t, Subscriber("203.0.113.1"), Subscriber("203.0.113.2"))
}
