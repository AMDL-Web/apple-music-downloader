//go:build unix || windows

package wrapperhost

import (
	"io"

	amwrapperhost "github.com/AMDL-Web/amcore-go/wrapperhost"
)

// InstanceID returns the canonical UUIDv5 instance identifier for username,
// delegating to github.com/AMDL-Web/amcore-go/wrapperhost.
func InstanceID(username string) string {
	return amwrapperhost.InstanceID(username)
}

type nativeHubHandle = amwrapperhost.NativeHub

func startNativeHub(runtimeDir, dataDir string, port int, log io.Writer, onEpochChange func()) (*nativeHubHandle, error) {
	return amwrapperhost.StartNativeHub(amwrapperhost.NativeHubConfig{
		RuntimeDir:    runtimeDir,
		DataDir:       dataDir,
		Port:          port,
		MaxAccounts:   MaxAccounts,
		Log:           log,
		OnEpochChange: onEpochChange,
	})
}
