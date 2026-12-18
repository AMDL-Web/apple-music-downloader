package wrapper

import (
	"context"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestProbeAccountHonorsSelectorAndHealth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	c := &Client{
		nowFn: func() time.Time { return now },
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Ready: true},
				{ID: "acct-cn-default", Name: "cn@example.com", Region: "cn", Ready: true, Default: true},
				{ID: "acct-cn-alt", Name: "cn-alt@example.com", Region: "CN", Ready: true},
				{ID: "acct-excluded", Name: "off@example.com", Region: "gb", Ready: true},
				{ID: "acct-not-ready", Name: "nr@example.com", Region: "us", Ready: false},
				{ID: "acct-no-region", Name: "nr2@example.com", Ready: true},
			}
		},
	}
	c.SetSchedulingExcluded([]string{"acct-excluded"})

	check := func(ctx context.Context, id, sf string) {
		t.Helper()
		got, region := c.ProbeAccount(ctx)
		if region != sf || sf != "" && amcore.AccountFromContext(got) != id {
			t.Fatalf("probe account %q/%q, want %q/%q", amcore.AccountFromContext(got), region, id, sf)
		}
	}
	check(t.Context(), "acct-cn-default", "cn")
	check(amcore.WithRegion(t.Context(), "jp"), "acct-jp", "jp")
	check(amcore.WithAccount(t.Context(), "acct-cn-alt"), "acct-cn-alt", "cn")
	check(amcore.WithRegion(t.Context(), "gb"), "", "")
	check(amcore.WithRegion(t.Context(), "us"), "", "")
	check(amcore.WithRegion(t.Context(), "de"), "", "")

	c.observeError(t.Context(), "acct-cn-default", amcore.ErrDeviceLimitReached)
	check(t.Context(), "", "")
	check(amcore.WithRegion(t.Context(), "cn"), "acct-cn-alt", "cn")
}
