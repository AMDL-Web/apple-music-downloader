package client

// Problem says what keeps Apple Music downloads from working and the amdl
// command that helps; both are empty while an account or remote wrapper is ready.
func (w WrapperStatus) Problem() (what, fix string) {
	switch {
	case !w.Ready:
		return "the Apple Music engine is not ready", "amdl wrapper status"
	case !w.LoggedIn:
		if w.Remote != nil && w.Remote.Configured && w.Remote.Error != "" {
			return "the remote decryption backend is unreachable: " + w.Remote.Error, "check wrapper.address and wrapper.token"
		}
		return "no Apple ID is signed in", "amdl wrapper login"
	}
	return "", ""
}
