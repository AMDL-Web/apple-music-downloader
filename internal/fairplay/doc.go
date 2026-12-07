// Package fairplay re-exports [github.com/AMDL-Web/amcore-go/fairplay] so
// internal callers and tools/temaridiff continue to reference amdl/internal/fairplay
// while sharing the single pure-Go Temari white-box implementation in amcore-go.
package fairplay

import amfairplay "github.com/AMDL-Web/amcore-go/fairplay"

// Template is a parsed FairPlay white-box decryption template.
type Template = amfairplay.Template

// Sentinel errors returned by [ParseTemplate] when white-box AES-128-CBC key
// extraction or 3-block self-verification fails.
var (
	ErrAESExtractFailed = amfairplay.ErrAESExtractFailed
	ErrAESVerifyFailed  = amfairplay.ErrAESVerifyFailed
)

// ParseTemplate parses the JSON payload of a wrapper /key reply into a [Template].
func ParseTemplate(data []byte) (*Template, error) {
	return amfairplay.ParseTemplate(data)
}
