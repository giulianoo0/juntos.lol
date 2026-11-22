package worker

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBasePolicyRefusesWhatOnlyMeansSomethingInside(t *testing.T) {
	strict := BasePolicy{}
	for _, good := range []string{"https://158.69.0.102:8443", "https://w7.workers.example.com", "https://[2a01:4f8::1]:8443/"} {
		require.NoError(t, strict.CheckBase(good), good)
	}
	for _, bad := range []string{
		"http://158.69.0.102:8443", "https://redis:6379", "https://app:8080", "https://localhost",
		"https://127.0.0.1", "https://10.0.0.5", "https://169.254.169.254", "https://[::1]", "https://[fd00::1]",
		"https://100.124.63.81", "https://127.1", "https://2130706433", "https://0x7f.1", "https://w.internal",
		"https://box.local", "https://u:p@w.example.com", "https://w.example.com/admin", "ftp://w.example.com",
		"https://[::ffff:127.0.0.1]", "", "https://",
	} {
		require.ErrorIs(t, strict.CheckBase(bad), ErrBaseRefused, bad)
	}
	tailnet := BasePolicy{Allow: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")}}
	require.NoError(t, tailnet.CheckBase("https://100.124.63.81:8443"))
	dev := BasePolicy{AllowPrivate: true}
	require.NoError(t, dev.CheckBase("http://127.0.0.1:8081"))
	require.NoError(t, dev.CheckBase("http://worker:8081"))
}

func TestBasePolicyDialChecksWhatTheNameResolvesTo(t *testing.T) {
	_, err := BasePolicy{}.Dial(context.Background(), "tcp", "localhost:80")
	require.ErrorIs(t, err, ErrBaseRefused)
}
