package store

import (
	"fmt"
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

func (s *Store) reconcileRulesAfterWrite(force bool) {
	if force {
		s.rulesStaleWrites = true
	}
	if len(s.ruleWrites) == 0 && s.rulesStaleWrites {
		s.rulesStaleWrites = false
		s.refreshServerDomains(DomainRules)
	}
}

// RefreshRules triggers an immediate re-read of processing rules from the backend.
func (s *Store) RefreshRules() {
	s.refreshServerDomains(DomainRules)
}

// FetchRulesNow performs an immediate authoritative GET /api/v1/rules read and
// invokes done on the UI thread with the fresh snapshot or an error reason.
// Used as a pre-save conflict check so delayed or blocked SSE events cannot
// allow stale editors to silently overwrite or resurrect rules.
func (s *Store) FetchRulesNow(done func(*client.Rules, string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		if done != nil {
			done(nil, locales.StoreNotConnected())
		}
		return
	}
	go func() {
		r, err := c.Rules(ctx)
		s.postIf(ctx, func() {
			if err != nil {
				if done != nil {
					done(nil, Reason(err))
				}
				return
			}
			cp := r
			s.Server.Rules = &cp
			s.Server.RulesErr = ""
			s.Server.FailedDomains &^= DomainRules
			s.markDirty(DirtyRules | DirtyServer)
			if done != nil {
				done(&cp, "")
			}
		})
	}()
}

// PutRule creates or updates a processing rule, calling done on the UI thread
// with an error reason on failure or "" on success.
func (s *Store) PutRule(id string, w client.RuleWrite, done func(reason string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		if done != nil {
			done(locales.StoreNotConnected())
		}
		return
	}
	seq := s.beginRuleWrite(id)
	go func() {
		r, err := c.PutRule(ctx, id, w)
		s.postIf(ctx, func() {
			if !s.finishRuleWrite(id, seq) {
				s.reconcileRulesAfterWrite(err != nil)
				if done != nil {
					done(ErrSaveSuperseded)
				}
				return
			}
			if err != nil {
				if done != nil {
					done(Reason(err))
				}
				s.reconcileRulesAfterWrite(true)
				return
			}
			rs := s.Server.Rules
			if rs == nil {
				rs = &client.Rules{}
				s.Server.Rules = rs
			}
			s.Server.RulesErr = ""
			if i := slices.IndexFunc(rs.Rules, func(x client.Rule) bool { return x.ID == id }); i >= 0 {
				rs.Rules[i] = r
			} else {
				rs.Rules = append(rs.Rules, r)
			}
			s.markDirty(DirtyRules | DirtyServer)
			if done != nil {
				done("")
			}
			s.reconcileRulesAfterWrite(false)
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
		if reason != "" && reason != ErrSaveSuperseded {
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
				s.reconcileRulesAfterWrite(err != nil)
				return
			}
			if err != nil {
				s.setNotice(locales.StoreRuleNotDeleted(label, Reason(err)), true)
				s.reconcileRulesAfterWrite(true)
				return
			}
			if rs := s.Server.Rules; rs != nil {
				rs.Rules = slices.DeleteFunc(rs.Rules, func(x client.Rule) bool { return x.ID == id })
			}
			s.markDirty(DirtyRules | DirtyServer)
			s.setNotice(locales.StoreDeletedItem(label), false)
			s.reconcileRulesAfterWrite(false)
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
				s.reconcileRulesAfterWrite(err != nil)
				return
			}
			if err != nil {
				s.setNotice(locales.StoreRulesDidNotReorder(Reason(err)), true)
				s.reconcileRulesAfterWrite(true)
				return
			}
			s.Server.Rules = &listing
			s.Server.RulesErr = ""
			s.markDirty(DirtyRules | DirtyServer)
			s.reconcileRulesAfterWrite(false)
		})
	}()
}

// RuleSamples fetches recent catalogued library tracks for live rule preview.
func (s *Store) RuleSamples(done func([]client.RuleSample, string)) {
	c, ctx := s.client, s.ctx
	if c == nil || done == nil {
		return
	}
	go func() {
		res, err := c.RuleSamples(ctx, "", 20)
		s.postIf(ctx, func() {
			if err != nil {
				done(nil, Reason(err))
				return
			}
			done(res.Samples, "")
		})
	}()
}

// ImportRules appends rules from a single rule or multi-rule bundle JSON
// document, calling done on the UI thread with the added rules or error reason.
// Each import gets its own write slot so concurrent imports never drop results.
func (s *Store) ImportRules(document string, done func(added []client.Rule, reason string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		if done != nil {
			done(nil, locales.StoreNotConnected())
		}
		return
	}
	writeKey := fmt.Sprintf("__import__:%d", s.ruleRevision+1)
	seq := s.beginRuleWrite(writeKey)
	go func() {
		added, err := c.ImportRules(ctx, document)
		s.postIf(ctx, func() {
			if !s.finishRuleWrite(writeKey, seq) {
				s.reconcileRulesAfterWrite(err != nil)
				if done != nil {
					done(nil, ErrSaveSuperseded)
				}
				return
			}
			if err != nil {
				if done != nil {
					done(nil, Reason(err))
				}
				s.reconcileRulesAfterWrite(true)
				return
			}
			rs := s.Server.Rules
			if rs == nil {
				rs = &client.Rules{}
				s.Server.Rules = rs
			}
			s.Server.RulesErr = ""
			for _, r := range added.Rules {
				if i := slices.IndexFunc(rs.Rules, func(x client.Rule) bool { return x.ID == r.ID }); i >= 0 {
					rs.Rules[i] = r
				} else {
					rs.Rules = append(rs.Rules, r)
				}
			}
			s.markDirty(DirtyRules | DirtyServer)
			if done != nil {
				done(added.Rules, "")
			}
			s.reconcileRulesAfterWrite(false)
		})
	}()
}

// RuleNotice shares local clipboard and export results with the main window.
func (s *Store) RuleNotice(text string, failed bool) { s.setNotice(text, failed) }
