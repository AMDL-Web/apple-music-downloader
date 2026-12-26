package jobs

import "context"

// artistReadStorefront follows the same account fallback as artist lookup.
// A wrapper can serve the account storefront without a local default. If the
// region is unknown, leave the add unpinned for the resolver to read later.
func (m *Manager) artistReadStorefront(ctx context.Context, link string) string {
	accounts := m.accountStorefronts()
	if accounts == nil || accounts.Serves(link) {
		return link
	}
	if sf := accounts.DefaultRegion(); sf != "" {
		return sf
	}
	if catalog := m.catalogReads(); catalog != nil {
		if sf, err := catalog.AccountStorefront(ctx); err == nil {
			return sf
		}
	}
	return ""
}
