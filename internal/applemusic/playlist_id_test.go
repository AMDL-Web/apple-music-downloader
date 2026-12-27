package applemusic

import "testing"

func TestParsePlaylistID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		raw            string
		wantKind       PlaylistKind
		wantCatalog    bool
		wantUserShared bool
		wantLibrary    bool
		wantValidCat   bool
		wantStr        string
	}{
		{
			name: "curated catalog", raw: "pl.f4d106fed2bd41149aaacabb233eb5eb",
			wantKind: PlaylistCatalogCurated, wantCatalog: true, wantValidCat: true, wantStr: "pl.f4d106fed2bd41149aaacabb233eb5eb",
		},
		{
			name: "replay personalized catalog", raw: "pl.rp-a700f16AklzR",
			wantKind: PlaylistCatalogCurated, wantCatalog: true, wantValidCat: true, wantStr: "pl.rp-a700f16AklzR",
		},
		{
			name: "user shared catalog", raw: "pl.u-abcDEF_123.4",
			wantKind: PlaylistCatalogUser, wantCatalog: true, wantUserShared: true, wantValidCat: true, wantStr: "pl.u-abcDEF_123.4",
		},
		{
			name: "trimmed user shared", raw: "  pl.u-abc123  ",
			wantKind: PlaylistCatalogUser, wantCatalog: true, wantUserShared: true, wantValidCat: true, wantStr: "pl.u-abc123",
		},
		{
			name: "personal library", raw: "p.ABC123xyz",
			wantKind: PlaylistLibrary, wantLibrary: true, wantStr: "p.ABC123xyz",
		},
		{
			name: "bare pl. prefix", raw: "pl.",
			wantKind: PlaylistUnknown, wantStr: "pl.",
		},
		{
			name: "bare pl.u- prefix", raw: "pl.u-",
			wantKind: PlaylistCatalogCurated, wantCatalog: true, wantValidCat: true, wantStr: "pl.u-",
		},
		{
			name: "bare p. prefix", raw: "p.",
			wantKind: PlaylistUnknown, wantStr: "p.",
		},
		{
			name: "catalog id with path traversal rejected by ValidCatalog", raw: "pl.u-abc/../../x",
			wantKind: PlaylistCatalogUser, wantCatalog: true, wantUserShared: true, wantValidCat: false, wantStr: "pl.u-abc/../../x",
		},
		{
			name: "empty", raw: "   ",
			wantKind: PlaylistUnknown, wantStr: "",
		},
		{
			name: "numeric album id", raw: "123456789",
			wantKind: PlaylistUnknown, wantStr: "123456789",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParsePlaylistID(tc.raw)
			if got.Kind() != tc.wantKind {
				t.Fatalf("Kind() = %v, want %v", got.Kind(), tc.wantKind)
			}
			if got.String() != tc.wantStr {
				t.Fatalf("String() = %q, want %q", got.String(), tc.wantStr)
			}
			if got.IsCatalog() != tc.wantCatalog {
				t.Fatalf("IsCatalog() = %v, want %v", got.IsCatalog(), tc.wantCatalog)
			}
			if got.IsUserShared() != tc.wantUserShared {
				t.Fatalf("IsUserShared() = %v, want %v", got.IsUserShared(), tc.wantUserShared)
			}
			if got.NeedsLibraryCoverToken() != tc.wantUserShared {
				t.Fatalf("NeedsLibraryCoverToken() = %v, want %v", got.NeedsLibraryCoverToken(), tc.wantUserShared)
			}
			if got.IsLibrary() != tc.wantLibrary {
				t.Fatalf("IsLibrary() = %v, want %v", got.IsLibrary(), tc.wantLibrary)
			}
			if got.ValidCatalog() != tc.wantValidCat {
				t.Fatalf("ValidCatalog() = %v, want %v", got.ValidCatalog(), tc.wantValidCat)
			}
			cat, ok := ParseCatalogPlaylistID(tc.raw)
			if ok != tc.wantValidCat {
				t.Fatalf("ParseCatalogPlaylistID(%q) ok = %v, want %v", tc.raw, ok, tc.wantValidCat)
			}
			if ok && cat.String() != tc.wantStr {
				t.Fatalf("ParseCatalogPlaylistID(%q) = %q, want %q", tc.raw, cat.String(), tc.wantStr)
			}
		})
	}
}
