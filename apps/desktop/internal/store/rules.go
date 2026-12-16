package store

import (
	"slices"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func (s *Store) beginRuleWrite(id string) uint64 {
	if s.ruleWrites == nil {
		s.ruleWrites = make(map[string]uint64)
	}
	s.ruleRevision++
	s.ruleWrites[id] = s.ruleRevision
	return s.ruleRevision
}

func (s *Store) finishRuleWrite(id string, seq uint64) bool {
	if s.ruleWrites[id] != seq {
		return false
	}
	delete(s.ruleWrites, id)
	return true
}

// PutRule creates or updates a processing rule, calling done on the UI thread
// with an error reason on failure or "" on success.
func (s *Store) PutRule(id string, w client.RuleWrite, done func(reason string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	seq := s.beginRuleWrite(id)
	go func() {
		r, err := c.PutRule(ctx, id, w)
		s.postIf(ctx, func() {
			if !s.finishRuleWrite(id, seq) {
				return
			}
			if err != nil {
				done(Reason(err))
				return
			}
			rs := s.Server.Rules
			if rs == nil {
				rs = &client.Rules{}
				s.Server.Rules = rs
			}
			if i := slices.IndexFunc(rs.Rules, func(x client.Rule) bool { return x.ID == id }); i >= 0 {
				rs.Rules[i] = r
			} else {
				rs.Rules = append(rs.Rules, r)
			}
			s.markDirty(DirtyRules | DirtyServer)
			done("")
		})
	}()
}

// SwitchRule toggles rule id optimistically and persists the change.
func (s *Store) SwitchRule(id, label string, on bool) {
	if rs := s.Server.Rules; rs != nil {
		if i := slices.IndexFunc(rs.Rules, func(x client.Rule) bool { return x.ID == id }); i >= 0 {
			rs.Rules[i].Enabled = on
			s.markDirty(DirtyRules | DirtyServer)
		}
	}
	s.PutRule(id, client.RuleWrite{Enabled: &on}, func(reason string) {
		if reason != "" {
			if label == "" {
				label = id
			}
			s.setNotice(locales.StoreRuleDidNotChange(label, reason), true)
			s.refreshServerDomains(DomainRules)
		}
	})
}

// DeleteRule removes processing rule id.
func (s *Store) DeleteRule(id, label string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	if label == "" {
		label = id
	}
	seq := s.beginRuleWrite(id)
	go func() {
		err := c.DeleteRule(ctx, id)
		s.postIf(ctx, func() {
			if !s.finishRuleWrite(id, seq) {
				return
			}
			if err != nil {
				s.setNotice(locales.StoreRuleNotDeleted(label, Reason(err)), true)
				return
			}
			if rs := s.Server.Rules; rs != nil {
				rs.Rules = slices.DeleteFunc(rs.Rules, func(x client.Rule) bool { return x.ID == id })
			}
			s.markDirty(DirtyRules | DirtyServer)
			s.setNotice(locales.StoreDeletedItem(label), false)
		})
	}()
}

// ReorderRules updates execution order optimistically and persists to the server.
func (s *Store) ReorderRules(ids []string) {
	c, ctx := s.client, s.ctx
	if c == nil || len(ids) == 0 {
		return
	}
	if rs := s.Server.Rules; rs != nil {
		byID := make(map[string]client.Rule, len(rs.Rules))
		for _, r := range rs.Rules {
			byID[r.ID] = r
		}
		reordered := make([]client.Rule, 0, len(ids))
		for _, id := range ids {
			if r, ok := byID[id]; ok {
				reordered = append(reordered, r)
			}
		}
		if len(reordered) == len(rs.Rules) {
			rs.Rules = reordered
			s.markDirty(DirtyRules | DirtyServer)
		}
	}
	seq := s.beginRuleWrite("__order__")
	go func() {
		listing, err := c.ReorderRules(ctx, ids)
		s.postIf(ctx, func() {
			if !s.finishRuleWrite("__order__", seq) {
				return
			}
			if err != nil {
				s.setNotice(locales.StoreRulesDidNotReorder(Reason(err)), true)
				s.refreshServerDomains(DomainRules)
				return
			}
			s.Server.Rules = &listing
			s.markDirty(DirtyRules | DirtyServer)
		})
	}()
}
