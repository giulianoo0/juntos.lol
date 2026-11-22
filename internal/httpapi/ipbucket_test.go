package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIPBucketFoldsAnIPv6SubnetIntoOne(t *testing.T) {
	require.Equal(t, "203.0.113.9", ipBucket("203.0.113.9"))
	require.Equal(t, "203.0.113.9", ipBucket("::ffff:203.0.113.9"))
	require.Equal(t, "2001:db8:1:2::/64", ipBucket("2001:db8:1:2::1"))
	require.Equal(t, ipBucket("2001:db8:1:2:aaaa::1"), ipBucket("2001:db8:1:2:ffff::9"))
	require.NotEqual(t, ipBucket("2001:db8:1:2::1"), ipBucket("2001:db8:1:3::1"))
	require.Equal(t, "", ipBucket(""))
}
