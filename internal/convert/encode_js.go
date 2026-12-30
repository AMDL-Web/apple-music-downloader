//go:build js

package convert

import "context"

// The browser app converts nothing; it only shares this package's types.
func (encoders) encodeFile(context.Context, Profile, string, string, string) error {
	return errNoEncoder
}
