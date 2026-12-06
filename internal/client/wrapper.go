package client

// Problem says what keeps Apple Music downloads from working and the amdl
// command that helps; both are empty while an account is signed in.
func (w WrapperStatus) Problem() (what, fix string) {
	switch {
	case !w.Ready:
		return "the Apple Music engine is not ready", "amdl wrapper status"
	case !w.LoggedIn:
		return "no Apple ID is signed in", "amdl wrapper login"
	}
	return "", ""
}
