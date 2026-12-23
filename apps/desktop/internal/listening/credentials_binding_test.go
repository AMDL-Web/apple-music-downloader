//go:build !js

package listening

import (
	"context"
	"errors"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/server"
)

func TestBindingIDRejectsStaleCredentialOpsAcrossInPlaceRestart(t *testing.T) {
	t.Parallel()
	lib := &Library{}

	if got := lib.BindingID(); got != 0 {
		t.Fatalf("initial BindingID = %d, want 0", got)
	}

	var calls int
	makeServices := func() server.LocalLibrary {
		return server.LocalLibrary{
			ExportAccountFiles: func(string) (amcore.AccountFiles, error) {
				calls++
				return amcore.AccountFiles{DeviceJSON: []byte(`{}`), SessionJSON: []byte(`{}`)}, nil
			},
			ImportAccountFiles: func(context.Context, amcore.AccountFiles, bool) (amcore.AccountInfo, error) {
				calls++
				return amcore.AccountInfo{ID: "acct-1", Ready: true}, nil
			},
			ImportWrapperDir: func(context.Context, string, bool) (amcore.WrapperImportResult, error) {
				calls++
				return amcore.WrapperImportResult{Account: amcore.AccountInfo{ID: "acct-1", Ready: true}}, nil
			},
			ResetLockedAccount: func(context.Context, string) error {
				calls++
				return nil
			},
		}
	}

	detach1 := lib.Attach(makeServices())
	id1 := lib.BindingID()
	if id1 == 0 {
		t.Fatal("BindingID after first Attach = 0")
	}

	// Simulate in-place server.ErrRestart: detach old binding, attach new binding.
	detach1()
	if got := lib.BindingID(); got != 0 {
		t.Fatalf("BindingID after detach = %d, want 0", got)
	}
	detach2 := lib.Attach(makeServices())
	defer detach2()
	id2 := lib.BindingID()
	if id2 <= id1 {
		t.Fatalf("BindingID did not advance across restart: id1=%d id2=%d", id1, id2)
	}

	// Every credential op using stale id1 (or 0) must fail with ErrBackendChanged
	// without invoking the new binding's callbacks.
	for _, badID := range []uint64{0, id1} {
		if _, err := lib.ExportAccountFiles(badID, "acct-1"); !errors.Is(err, ErrBackendChanged) {
			t.Errorf("ExportAccountFiles(%d) err = %v, want ErrBackendChanged", badID, err)
		}
		if _, err := lib.ImportAccountFiles(t.Context(), badID, amcore.AccountFiles{}, true); !errors.Is(err, ErrBackendChanged) {
			t.Errorf("ImportAccountFiles(%d) err = %v, want ErrBackendChanged", badID, err)
		}
		if _, err := lib.ImportWrapperDir(t.Context(), badID, "/tmp/wrapper", true); !errors.Is(err, ErrBackendChanged) {
			t.Errorf("ImportWrapperDir(%d) err = %v, want ErrBackendChanged", badID, err)
		}
		if err := lib.ResetLockedAccount(t.Context(), badID, "acct-1"); !errors.Is(err, ErrBackendChanged) {
			t.Errorf("ResetLockedAccount(%d) err = %v, want ErrBackendChanged", badID, err)
		}
	}
	if calls != 0 {
		t.Fatalf("stale binding IDs invoked %d backend callbacks, want 0", calls)
	}

	// Current binding id2 succeeds.
	if _, err := lib.ExportAccountFiles(id2, "acct-1"); err != nil {
		t.Fatalf("ExportAccountFiles(id2): %v", err)
	}
	if _, err := lib.ImportAccountFiles(t.Context(), id2, amcore.AccountFiles{}, false); err != nil {
		t.Fatalf("ImportAccountFiles(id2): %v", err)
	}
	if _, err := lib.ImportWrapperDir(t.Context(), id2, "/tmp/wrapper", false); err != nil {
		t.Fatalf("ImportWrapperDir(id2): %v", err)
	}
	if err := lib.ResetLockedAccount(t.Context(), id2, "acct-1"); err != nil {
		t.Fatalf("ResetLockedAccount(id2): %v", err)
	}
	if calls != 4 {
		t.Fatalf("current binding invoked %d callbacks, want 4", calls)
	}
}
