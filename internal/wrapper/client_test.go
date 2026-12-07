package wrapper

import (
	"context"
	"errors"
	"testing"
)

func TestOpenEmptyStatus(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Ready || st.LoggedIn || !st.LoginSupported || !st.Listed {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.Regions == nil || len(st.Regions) != 0 {
		t.Fatalf("Regions = %#v, want non-nil empty slice", st.Regions)
	}

	if _, err := c.MusicToken(context.Background(), ""); !errors.Is(err, ErrNoToken) {
		t.Fatalf("MusicToken on empty engine = %v, want ErrNoToken", err)
	}
	if err := c.LogoutAccount(context.Background(), "missing"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("LogoutAccount(missing) = %v, want ErrAccountNotFound", err)
	}
}
