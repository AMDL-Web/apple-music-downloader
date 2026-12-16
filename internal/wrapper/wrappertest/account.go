// Package wrappertest builds isolated native account fixtures for adapter tests.
package wrappertest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/account"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
)

// SeedAccount installs an offline fixture for the given account selector.
func SeedAccount(t *testing.T, stateDir, id, user, storefront, dsid, mut string) {
	t.Helper()
	ad := filepath.Join(stateDir, "accounts", id)
	devID, err := fairplay.IdentityFromUsername(user)
	if err != nil {
		t.Fatal(err)
	}
	prof := &account.DeviceProfile{
		AndroidID:  devID.AndroidID,
		GUID:       devID.GUID,
		DeviceID:   devID.DeviceID,
		Storefront: storefront,
		State: account.StateBody{
			Profile:       account.ProfileStore,
			ProfileData:   make([]byte, 60),
			Secondary:     make([]byte, 272),
			EncryptedSeed: make([]byte, 32),
			ExtraData:     make([]byte, 8),
		},
	}
	sess := &account.StoreSession{
		DSID:                     dsid,
		PasswordToken:            "tok-" + dsid,
		Storefront:               storefront,
		GUID:                     devID.GUID,
		Cookies:                  &account.CookieJar{},
		MediaUserToken:           mut,
		MediaUserTokenAcquiredAt: float64(time.Now().Unix()),
	}
	if err := account.SaveProfile(filepath.Join(ad, "device.json"), prof); err != nil {
		t.Fatal(err)
	}
	if err := account.SaveRunSession(filepath.Join(ad, "session.json"), sess); err != nil {
		t.Fatal(err)
	}
}
