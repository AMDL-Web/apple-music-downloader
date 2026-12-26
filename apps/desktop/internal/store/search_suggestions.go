package store

import (
	"context"
	"strings"
	"time"
)

const (
	suggestionDelay = 140 * time.Millisecond
	suggestionLimit = 6
)

// Suggest reads completions for the focused field. Its lifetime is shorter
// than the catalog query: losing focus cancels only this read. A backend
// without the optional endpoint leaves the ordinary search untouched.
func (s *Store) Suggest(term string, show func([]string)) context.CancelFunc {
	c, sf, epoch := s.client, s.searchStorefront(), s.dbEpoch
	ctx, cancel := context.WithCancel(s.ctx)
	s.after(suggestionDelay, func() {
		if ctx.Err() != nil {
			return
		}
		go func() {
			r, err := c.SearchSuggestions(ctx, term, sf, suggestionLimit)
			if err != nil {
				return
			}
			var items []string
			for _, raw := range r.Suggestions {
				item, _ := SearchTerm(raw, false)
				if item == "" || strings.EqualFold(item, term) {
					continue
				}
				items = append(items, item)
				if len(items) == suggestionLimit {
					break
				}
			}
			if len(items) > 0 {
				s.postEpoch(ctx, epoch, func() { show(items) })
			}
		}()
	})
	return cancel
}
