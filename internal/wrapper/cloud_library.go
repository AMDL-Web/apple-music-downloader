package wrapper

import (
	"strings"

	"github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

// Manager replaces its client on login/import. Never reuse a DAAP session
// across either a native client generation or a library identity change.
type cloudSession struct {
	native    *amcore.Client
	libraryID string
	client    *cloudlibrary.Client
}

func (c *Client) CloudLibrary(accountID, persistentLibraryID string) (*cloudlibrary.Client, error) {
	if c == nil || c.mgr == nil {
		return nil, ErrUnavailable
	}
	if strings.TrimSpace(accountID) == "" {
		return nil, ErrAccountNotFound
	}
	if len(persistentLibraryID) != 16 || strings.Trim(persistentLibraryID, "0123456789ABCDEF") != "" {
		return nil, cloudlibrary.ErrInvalidRequest
	}
	c.cloudMu.Lock()
	defer c.cloudMu.Unlock()
	// A remote decryptor may coexist with local accounts. Only the native
	// manager can supply the exact account for a cloud library session.
	native, info, err := c.mgr.Account(accountID)
	if err != nil {
		return nil, mapError(err)
	}
	if info.ID != accountID {
		return nil, ErrAccountNotFound
	}
	if info.Locked {
		return nil, ErrCredentialLocked
	}
	if native == nil || !info.Ready || c.isSchedulingExcluded(accountID) || c.health.State(accountID).Degraded(c.now()) {
		return nil, ErrUnavailable
	}
	if hit := c.cloudClients[accountID]; hit.native == native && hit.libraryID == persistentLibraryID {
		return hit.client, nil
	}
	client, err := native.CloudLibrary(cloudlibrary.WithPersistentLibraryID(persistentLibraryID))
	if err != nil {
		return nil, err
	}
	if c.cloudClients == nil {
		c.cloudClients = make(map[string]cloudSession)
	}
	c.cloudClients[accountID] = cloudSession{native: native, libraryID: persistentLibraryID, client: client}
	return client, nil
}
