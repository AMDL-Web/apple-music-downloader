//go:build !linux && !darwin

package jobs

type localFSDevCache struct{}

func newLocalFSDevCache() *localFSDevCache { return nil }

func statLocalDirIdentity(string, *localFSDevCache) (dirIdentity, bool) {
	return dirIdentity{}, false
}
