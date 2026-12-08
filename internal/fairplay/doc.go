// Package fairplay re-exports [github.com/AMDL-Web/amcore-go/fairplay] so
// tools/temaridiff can continue referencing amdl/internal/fairplay while
// sharing the single implementation in amcore-go.
package fairplay

import amfairplay "github.com/AMDL-Web/amcore-go/fairplay"

// Template is a parsed FairPlay content key resolved to verified standard
// AES-128-CBC by amcore-go/fairplay (with no runtime white-box execution).
type Template = amfairplay.Template

// Sentinel errors returned by [ParseTemplate] when legacy template AES-128-CBC
// key extraction or 3-block self-verification fails.
var (
	ErrAESExtractFailed = amfairplay.ErrAESExtractFailed
	ErrAESVerifyFailed  = amfairplay.ErrAESVerifyFailed
)

// ParseTemplate parses the JSON payload of a wrapper /key reply into a [Template].
func ParseTemplate(data []byte) (*Template, error) {
	return amfairplay.ParseTemplate(data)
}
