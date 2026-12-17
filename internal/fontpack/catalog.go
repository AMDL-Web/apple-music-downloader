// Package fontpack manages on-demand, SHA-256-verified installation and serving
// of the open-source IBM Plex Sans SC / JP font pack (SIL Open Font License 1.1).
//
// Linux and Windows desktop builds download hinted OTF faces into the user's
// local cache directory and register them with MyGo at runtime. The backend
// server downloads hinted WOFF2 faces into its data directory and serves them
// same-origin under /wasm/fonts/ for browser /wasm/ sessions.
package fontpack

import (
	"fmt"
	"strings"
)

const (
	// PackID identifies the managed font pack on disk and in API responses.
	PackID = "ibm-plex-sans-cjk"
	// PackVersion pins the exact upstream IBM Plex Latin/SC/JP release trio.
	PackVersion = "sans-1.3.6_sc-1.1.0_jp-3.0.0"

	// FamilyLatin, FamilySC, and FamilyJP are the registered family names used
	// in Theme.Font. FamilyLatin leads the stack so its standard 1.30em vertical
	// metrics (lineGap=0) govern line boxes instead of the 2.00em lineGap baked
	// into IBM Plex Sans SC/JP.
	FamilyLatin = "IBM Plex Sans"
	FamilySC    = "IBM Plex Sans SC"
	FamilyJP    = "IBM Plex Sans JP"

	// StylesheetName is the generated CSS file served under /wasm/fonts/.
	StylesheetName = "plex-fonts.css"
	// LicenseFileName is the verbatim SIL OFL 1.1 license bundled with the pack.
	LicenseFileName = "LICENSE.txt"

	// Upstream mirror prefixes for pinned official IBM/plex tags.
	defaultPrimaryBase  = "https://cdn.jsdelivr.net/gh/IBM/plex@"
	defaultFallbackBase = "https://raw.githubusercontent.com/IBM/plex/"
)

// Format selects the font container format stored by a Manager.
type Format string

const (
	// FormatOTF stores hinted OpenType (CFF) files for native desktop engines.
	FormatOTF Format = "otf"
	// FormatWOFF2 stores hinted WOFF2 files for same-origin browser /wasm/ serving.
	FormatWOFF2 Format = "woff2"
)

// State describes the installation state of the font pack.
type State string

const (
	StateNotInstalled State = "not_installed"
	StateDownloading  State = "downloading"
	StateReady        State = "ready"
	StateUnavailable  State = "unavailable"
	StateError        State = "error"
)

// Status is the JSON snapshot returned by GET /api/v1/system/fonts and used by
// desktop Settings -> Appearance.
type Status struct {
	State           State  `json:"state"`
	PackID          string `json:"pack_id"`
	Version         string `json:"version"`
	Format          Format `json:"format,omitempty"`
	CanInstall      bool   `json:"can_install"`
	SystemInstalled bool   `json:"system_installed,omitempty"`
	FilesReady      int    `json:"files_ready,omitempty"`
	FilesTotal      int    `json:"files_total,omitempty"`
	DownloadedBytes int64  `json:"downloaded_bytes,omitempty"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	InstalledBytes  int64  `json:"installed_bytes,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Asset describes a single immutable file in the font pack.
type Asset struct {
	// Name is the local filename inside the pack directory.
	Name string
	// Family is FamilySC, FamilyJP, or "" for non-font files like LICENSE.txt.
	Family string
	// WeightRange is the CSS font-weight descriptor range for WOFF2 stylesheets.
	WeightRange string
	// Size is the exact expected byte length.
	Size int64
	// SHA256 is the exact lowercase hex SHA-256 digest.
	SHA256 string
	// Tag is the pinned upstream Git tag in IBM/plex.
	Tag string
	// RepoPath is the file path inside the IBM/plex repository at Tag.
	RepoPath string
}

var licenseAsset = Asset{
	Name:     LicenseFileName,
	Size:     4456,
	SHA256:   "7e6b2818edbd8f6a01ae80641cc8f16a51080d08fb4e532be3a0b6f74adb07da",
	Tag:      "@ibm/plex-sans-sc@1.1.0",
	RepoPath: "packages/plex-sans-sc/LICENSE.txt",
}

var otfAssets = []Asset{
	{
		Name:        "IBMPlexSans-Regular.otf",
		Family:      FamilyLatin,
		WeightRange: "100 450",
		Size:        141380,
		SHA256:      "ddbbb4cf24c2d4297cb9ba36dd00c27cea3e9065bfb1777809c49ae18809da93",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/otf/IBMPlexSans-Regular.otf",
	},
	{
		Name:        "IBMPlexSans-Medium.otf",
		Family:      FamilyLatin,
		WeightRange: "451 560",
		Size:        147804,
		SHA256:      "4ecb017078a66f7e5f9a3ae76e2112ecc78a95ea7c505bc2a8feb688a86e2a29",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/otf/IBMPlexSans-Medium.otf",
	},
	{
		Name:        "IBMPlexSans-SemiBold.otf",
		Family:      FamilyLatin,
		WeightRange: "561 660",
		Size:        148460,
		SHA256:      "fd84d59cdcd3139e0ab3cf477b0abd3ba9f4aae2b58d10ca6b1bfa64abad046f",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/otf/IBMPlexSans-SemiBold.otf",
	},
	{
		Name:        "IBMPlexSans-Bold.otf",
		Family:      FamilyLatin,
		WeightRange: "661 900",
		Size:        144852,
		SHA256:      "ccc611754dfd57859d66e75cd530e3d23aa94bba1a6ce34913ee6d98818b4899",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/otf/IBMPlexSans-Bold.otf",
	},
	{
		Name:        "IBMPlexSansSC-Regular.otf",
		Family:      FamilySC,
		WeightRange: "100 450",
		Size:        6975144,
		SHA256:      "fc42109cec4e0af7efd4d4d7f6de138d00e87b8b48987432808e43af33580530",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/otf/hinted/IBMPlexSansSC-Regular.otf",
	},
	{
		Name:        "IBMPlexSansSC-Medium.otf",
		Family:      FamilySC,
		WeightRange: "451 560",
		Size:        7098744,
		SHA256:      "0c6f731e82267b9c1159b5fd424ebfaec1d8e66d4f2924d2f4d75567ca98b750",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/otf/hinted/IBMPlexSansSC-Medium.otf",
	},
	{
		Name:        "IBMPlexSansSC-SemiBold.otf",
		Family:      FamilySC,
		WeightRange: "561 660",
		Size:        7077708,
		SHA256:      "de742347a08883a5dc8328da496e45e7b661900204e307cfa4c07920a403b260",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/otf/hinted/IBMPlexSansSC-SemiBold.otf",
	},
	{
		Name:        "IBMPlexSansSC-Bold.otf",
		Family:      FamilySC,
		WeightRange: "661 900",
		Size:        6812584,
		SHA256:      "cfd4c5a23c4924a45457c5d44b4e264b003d0f51cf60e6290a893c9ba5bec010",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/otf/hinted/IBMPlexSansSC-Bold.otf",
	},
	{
		Name:        "IBMPlexSansJP-Regular.otf",
		Family:      FamilyJP,
		WeightRange: "100 450",
		Size:        4234536,
		SHA256:      "104b96ea945c497a82ff50bc40e52fd2f2c7aa492df08d605a9ab8638375be5e",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/otf/hinted/IBMPlexSansJP-Regular.otf",
	},
	{
		Name:        "IBMPlexSansJP-Medium.otf",
		Family:      FamilyJP,
		WeightRange: "451 560",
		Size:        4348844,
		SHA256:      "83d0393ff2f208feaa013f2e14f64e18164c3b6f0b4b271a5bb80ba770340a59",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/otf/hinted/IBMPlexSansJP-Medium.otf",
	},
	{
		Name:        "IBMPlexSansJP-SemiBold.otf",
		Family:      FamilyJP,
		WeightRange: "561 660",
		Size:        4378004,
		SHA256:      "48c271572019cd6de270d0ef11fdf3ef7d8460e3a631236bf3544734f8d8370d",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/otf/hinted/IBMPlexSansJP-SemiBold.otf",
	},
	{
		Name:        "IBMPlexSansJP-Bold.otf",
		Family:      FamilyJP,
		WeightRange: "661 900",
		Size:        4225612,
		SHA256:      "ae5ac772643b79fb7470f4e3490e909a2549f20271d91f8f51afd4577ed2c07e",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/otf/hinted/IBMPlexSansJP-Bold.otf",
	},
	licenseAsset,
}

var woff2Assets = []Asset{
	{
		Name:        "IBMPlexSans-Regular.woff2",
		Family:      FamilyLatin,
		WeightRange: "100 450",
		Size:        65080,
		SHA256:      "78efbe80177406a1b80d5925e706e3366290bf0d5309d7b0bd2d7f0d607f3c4c",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/woff2/IBMPlexSans-Regular.woff2",
	},
	{
		Name:        "IBMPlexSans-Medium.woff2",
		Family:      FamilyLatin,
		WeightRange: "451 560",
		Size:        69148,
		SHA256:      "0497fab52b9c10f9efbec00be509b16d449a1e277098f03af929ef1e7cbddb54",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/woff2/IBMPlexSans-Medium.woff2",
	},
	{
		Name:        "IBMPlexSans-SemiBold.woff2",
		Family:      FamilyLatin,
		WeightRange: "561 660",
		Size:        69388,
		SHA256:      "0fe2655c3c88b0b4c578b0046333fde7fb60d18419b9d07b4a1e115ac893e7f6",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/woff2/IBMPlexSans-SemiBold.woff2",
	},
	{
		Name:        "IBMPlexSans-Bold.woff2",
		Family:      FamilyLatin,
		WeightRange: "661 900",
		Size:        65012,
		SHA256:      "0ee7512b5d3b040fe7c0b874df0965b357777d3929f627dfea202ff63834d05d",
		Tag:         "@ibm/plex-sans@1.3.6",
		RepoPath:    "packages/plex-sans/fonts/complete/woff2/IBMPlexSans-Bold.woff2",
	},
	{
		Name:        "IBMPlexSansSC-Regular.woff2",
		Family:      FamilySC,
		WeightRange: "100 450",
		Size:        3813972,
		SHA256:      "dc51399ce38f7200806df891476d7216a81c8aede47284e421a54413608c407c",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/woff2/hinted/IBMPlexSansSC-Regular.woff2",
	},
	{
		Name:        "IBMPlexSansSC-Medium.woff2",
		Family:      FamilySC,
		WeightRange: "451 560",
		Size:        3982736,
		SHA256:      "e0b63393631466eaca682444a0734eac6f3d6e9667d133e50ae1eeafae525cb6",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/woff2/hinted/IBMPlexSansSC-Medium.woff2",
	},
	{
		Name:        "IBMPlexSansSC-SemiBold.woff2",
		Family:      FamilySC,
		WeightRange: "561 660",
		Size:        4020292,
		SHA256:      "31c2e2375deec6d2ea3d371bec2d3cb2bfe43a51a9e8af986d5b25cd7cb279d3",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/woff2/hinted/IBMPlexSansSC-SemiBold.woff2",
	},
	{
		Name:        "IBMPlexSansSC-Bold.woff2",
		Family:      FamilySC,
		WeightRange: "661 900",
		Size:        3874964,
		SHA256:      "359d084a1aa6a4376bd6544d154c0aa0ba2c7d1e8866aca2ef5cf7626c0465f5",
		Tag:         "@ibm/plex-sans-sc@1.1.0",
		RepoPath:    "packages/plex-sans-sc/fonts/complete/woff2/hinted/IBMPlexSansSC-Bold.woff2",
	},
	{
		Name:        "IBMPlexSansJP-Regular.woff2",
		Family:      FamilyJP,
		WeightRange: "100 450",
		Size:        2282284,
		SHA256:      "ec27e9b75cd90a6f7abe96ede49d00b151eb5b1c2c886bfe9b4fc845f40be1ff",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/woff2/hinted/IBMPlexSansJP-Regular.woff2",
	},
	{
		Name:        "IBMPlexSansJP-Medium.woff2",
		Family:      FamilyJP,
		WeightRange: "451 560",
		Size:        2417812,
		SHA256:      "48bcbdb2bca0ddea63b86ec6aaa96baf49861955b2b9498299d5c0808d023b37",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/woff2/hinted/IBMPlexSansJP-Medium.woff2",
	},
	{
		Name:        "IBMPlexSansJP-SemiBold.woff2",
		Family:      FamilyJP,
		WeightRange: "561 660",
		Size:        2439764,
		SHA256:      "88c41ab69fd76c6211b47332d855d58ed20359b01b24e8bd2697c2c87e181f2c",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/woff2/hinted/IBMPlexSansJP-SemiBold.woff2",
	},
	{
		Name:        "IBMPlexSansJP-Bold.woff2",
		Family:      FamilyJP,
		WeightRange: "661 900",
		Size:        2352756,
		SHA256:      "38336fbb169ae1b7b6ca2539332e1d59c9be222227659d23f8eb70ecda60337d",
		Tag:         "@ibm/plex-sans-jp@3.0.0",
		RepoPath:    "packages/plex-sans-jp/fonts/complete/woff2/hinted/IBMPlexSansJP-Bold.woff2",
	},
	licenseAsset,
}

// Assets returns a copy of the immutable asset list for format.
func Assets(format Format) []Asset {
	var src []Asset
	switch format {
	case FormatOTF:
		src = otfAssets
	case FormatWOFF2:
		src = woff2Assets
	default:
		return nil
	}
	out := make([]Asset, len(src))
	copy(out, src)
	return out
}

// TotalSize returns the exact combined byte size of every file in format.
func TotalSize(format Format) int64 {
	var total int64
	for _, a := range Assets(format) {
		total += a.Size
	}
	return total
}

// Stylesheet returns the CSS @font-face rules for the same-origin WOFF2 pack.
// URLs are relative to /wasm/fonts/ so reverse-proxy subpaths keep working.
// CJK faces override vertical metrics to match IBM Plex Sans Latin (1.30em,
// lineGap=0) instead of their upstream 2.00em hhea lineGap.
func Stylesheet(assets []Asset) string {
	var b strings.Builder
	b.WriteString("/* IBM Plex Sans + SC / JP (SIL Open Font License 1.1) */\n")
	for _, a := range assets {
		if a.Family == "" || !strings.HasSuffix(a.Name, ".woff2") {
			continue
		}
		if a.Family == FamilySC || a.Family == FamilyJP {
			fmt.Fprintf(&b, "@font-face {\n  font-family: %q;\n  src: url(%q) format(\"woff2\");\n  font-weight: %s;\n  font-style: normal;\n  font-display: swap;\n  ascent-override: 102.5%%;\n  descent-override: 27.5%%;\n  line-gap-override: 0%%;\n}\n",
				a.Family, a.Name, a.WeightRange)
			continue
		}
		fmt.Fprintf(&b, "@font-face {\n  font-family: %q;\n  src: url(%q) format(\"woff2\");\n  font-weight: %s;\n  font-style: normal;\n  font-display: swap;\n}\n",
			a.Family, a.Name, a.WeightRange)
	}
	return b.String()
}
