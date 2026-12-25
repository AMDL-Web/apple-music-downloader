package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// UpgradeGuide names the document that lists removed keys and variables, so a
// startup failure or warning about one of them tells the operator where to look.
const UpgradeGuide = "docs/upgrading-to-2.0.md"

// Load reads the combined config file, clamps oversized limits, and
// validates the result.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Default(), err
	}
	return loadBytes(path, raw)
}

// retiredKeys are keys a config.yaml written by an earlier version may still
// hold, with what replaces each. PUT /api/v1/config wrote every key into the
// file, so failing on them as unknown keys would stop an upgraded install from
// starting; the loader drops them instead and RetiredKeys names them for a
// startup warning.
var retiredKeys = map[string]string{
	"download.force_overwrite":      "records decide what downloads; download.overwrite_existing replaces a file already at a track's path, and Reset downloads a record again",
	"download.integrity_mode":       "amdl verifies all audio codecs in pure Go when download.check_integrity is enabled",
	"tools.ffmpeg":                  "amdl muxes and verifies all audio codecs in pure Go and no longer uses ffmpeg",
	"wrapper.data_dir":              "amdl now runs Apple Music natively in-process; remote wrappers are configured via wrapper.address",
	"wrapper.login_timeout_seconds": "remote wrapper compatibility no longer performs remote account login",
	"catalog.media_user_token":      "amdl reads each account's media-user-token natively in-process",
}

// retiredSections are top-level YAML sections whose keys have all been retired.
// If a config file leaves one empty or null (for example a commented-out tools
// section) or becomes empty once its retired keys are dropped, the section node
// itself is removed so unknownKeys does not reject it.
var retiredSections = map[string]bool{
	"tools": true,
}

// RetiredKey is a retired key found in a config file and what replaces it.
type RetiredKey struct {
	Key         string
	Replacement string
}

// RetiredKeys returns the retired keys the file at path holds, sorted. Load
// ignores them; the caller logs a warning for each. An unreadable file yields
// none: Load reports that.
func RetiredKeys(path string) []RetiredKey {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	_, dropped := dropRetiredKeys(raw)
	return retiredReplacements(dropped)
}

func retiredReplacements(dropped []string) []RetiredKey {
	out := make([]RetiredKey, 0, len(dropped))
	for _, key := range dropped {
		out = append(out, RetiredKey{Key: key, Replacement: retiredKeys[key]})
	}
	return out
}

// dropRetiredKeys returns raw without the retiredKeys leaves and the dotted
// keys it removed, sorted. It operates on yaml.Node (resolving aliases and
// YAML merge keys <<) so retired settings supplied via merges are dropped
// while unquoted scalar spellings (such as numeric or date-like paths) remain
// untouched for the typed decoder. A document that does not parse as a map of
// sections is returned unchanged, leaving the error to the typed decoder.
func dropRetiredKeys(raw []byte) ([]byte, []string) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) != 1 {
		return raw, nil
	}
	sections, isMap, err := flattenMappingChecked(doc.Content[0], 0)
	if err != nil || !isMap {
		return raw, nil
	}
	var dropped []string
	changed := false
	keptSections := make([]*yaml.Node, 0, len(sections))
	for i := 0; i+1 < len(sections); i += 2 {
		sectionNode, valNode := sections[i], sections[i+1]
		if sectionNode.Kind != yaml.ScalarNode {
			keptSections = append(keptSections, sectionNode, valNode)
			continue
		}
		section := sectionNode.Value
		resolved, rerr := resolveAliasChecked(valNode)
		if rerr != nil {
			return raw, nil
		}
		if retiredSections[section] && resolved != nil && resolved.Kind == yaml.ScalarNode && resolved.Tag == "!!null" {
			changed = true
			continue
		}
		leaves, isMap, lerr := flattenMappingChecked(valNode, 0)
		if lerr != nil {
			return raw, nil
		}
		if !isMap {
			keptSections = append(keptSections, sectionNode, valNode)
			continue
		}
		kept := make([]*yaml.Node, 0, len(leaves))
		for j := 0; j+1 < len(leaves); j += 2 {
			if leaves[j].Kind == yaml.ScalarNode {
				key := section + "." + leaves[j].Value
				if _, retired := retiredKeys[key]; retired {
					dropped = append(dropped, key)
					changed = true
					continue
				}
			}
			kept = append(kept, leaves[j], leaves[j+1])
		}
		if len(kept) == 0 && retiredSections[section] {
			changed = true
			continue
		}
		keptSections = append(keptSections, sectionNode, &yaml.Node{
			Kind:    yaml.MappingNode,
			Tag:     "!!map",
			Content: kept,
		})
	}
	if !changed {
		return raw, nil
	}
	rebuilt := yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{{
			Kind:    yaml.MappingNode,
			Tag:     "!!map",
			Content: keptSections,
		}},
	}
	out, err := yaml.Marshal(&rebuilt)
	if err != nil {
		return raw, nil
	}
	slices.Sort(dropped)
	dropped = slices.Compact(dropped)
	return out, dropped
}

const maxYAMLFlattenNodes = 8192

var (
	errYAMLFlattenLimit = errors.New("YAML alias/merge expansion exceeds complexity limit")
	errYAMLAliasCycle   = errors.New("YAML contains cyclic or invalid alias")
)

func resolveAliasChecked(n *yaml.Node) (*yaml.Node, error) {
	for i := 0; i < 16 && n != nil && n.Kind == yaml.AliasNode && n.Alias != nil; i++ {
		n = n.Alias
	}
	if n != nil && n.Kind == yaml.AliasNode {
		return nil, errYAMLAliasCycle
	}
	return n, nil
}

func cloneNode(n *yaml.Node, depth int, budget *int, visiting map[*yaml.Node]bool) (*yaml.Node, error) {
	if n == nil {
		return nil, nil
	}
	if depth > 32 {
		return nil, errYAMLFlattenLimit
	}
	var err error
	n, err = resolveAliasChecked(n)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, nil
	}
	if visiting[n] {
		return nil, errYAMLAliasCycle
	}
	if *budget <= 0 {
		return nil, errYAMLFlattenLimit
	}
	*budget--
	cp := *n
	cp.Anchor = ""
	if len(n.Content) > 0 {
		visiting[n] = true
		defer delete(visiting, n)
		cp.Content = make([]*yaml.Node, len(n.Content))
		for i, child := range n.Content {
			cloned, err := cloneNode(child, depth+1, budget, visiting)
			if err != nil {
				return nil, err
			}
			cp.Content[i] = cloned
		}
	}
	return &cp, nil
}

// flattenMapping expands YAML merge keys (<<) and aliases in a mapping node
// with standard precedence (explicit keys win over merged keys; earlier
// sequence merge entries win over later ones) while keeping every scalar node's
// original spelling and preserving duplicate explicit keys for strict decoding.
// A shared node budget and cycle set prevent YAML alias bombs from exhausting
// CPU or memory before yaml.v3's typed decoder runs.
func flattenMapping(n *yaml.Node, depth int) ([]*yaml.Node, bool) {
	nodes, isMap, err := flattenMappingChecked(n, depth)
	return nodes, isMap && err == nil
}

func flattenMappingChecked(n *yaml.Node, depth int) ([]*yaml.Node, bool, error) {
	budget := maxYAMLFlattenNodes
	return flattenMappingBounded(n, depth, &budget, map[*yaml.Node]bool{})
}

func flattenMappingBounded(n *yaml.Node, depth int, budget *int, visiting map[*yaml.Node]bool) ([]*yaml.Node, bool, error) {
	if depth > 16 {
		return nil, false, errYAMLFlattenLimit
	}
	var err error
	n, err = resolveAliasChecked(n)
	if err != nil {
		return nil, false, err
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, false, nil
	}
	if visiting[n] {
		return nil, false, errYAMLAliasCycle
	}
	if *budget <= 0 {
		return nil, false, errYAMLFlattenLimit
	}
	*budget--
	visiting[n] = true
	defer delete(visiting, n)

	out := make([]*yaml.Node, 0, len(n.Content))
	seen := make(map[string]bool, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
			continue
		}
		seen[k.Value] = true
		ck, err := cloneNode(k, depth+1, budget, visiting)
		if err != nil {
			return nil, false, err
		}
		cv, err := cloneNode(v, depth+1, budget, visiting)
		if err != nil {
			return nil, false, err
		}
		out = append(out, ck, cv)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Tag != "!!merge" {
			continue
		}
		target, err := resolveAliasChecked(v)
		if err != nil {
			return nil, false, err
		}
		switch {
		case target != nil && target.Kind == yaml.MappingNode:
			merged, _, err := flattenMappingBounded(target, depth+1, budget, visiting)
			if err != nil {
				return nil, false, err
			}
			for j := 0; j+1 < len(merged); j += 2 {
				if !seen[merged[j].Value] {
					seen[merged[j].Value] = true
					out = append(out, merged[j], merged[j+1])
				}
			}
		case target != nil && target.Kind == yaml.SequenceNode:
			if visiting[target] {
				return nil, false, errYAMLAliasCycle
			}
			visiting[target] = true
			validSeq := true
			var seqMerged []*yaml.Node
			for _, item := range target.Content {
				if *budget <= 0 {
					delete(visiting, target)
					return nil, false, errYAMLFlattenLimit
				}
				merged, isMap, err := flattenMappingBounded(item, depth+1, budget, visiting)
				if err != nil {
					delete(visiting, target)
					return nil, false, err
				}
				if !isMap {
					validSeq = false
					break
				}
				seqMerged = append(seqMerged, merged...)
			}
			delete(visiting, target)
			if validSeq {
				for j := 0; j+1 < len(seqMerged); j += 2 {
					if !seen[seqMerged[j].Value] {
						seen[seqMerged[j].Value] = true
						out = append(out, seqMerged[j], seqMerged[j+1])
					}
				}
			} else {
				ck, err := cloneNode(k, depth+1, budget, visiting)
				if err != nil {
					return nil, false, err
				}
				cv, err := cloneNode(v, depth+1, budget, visiting)
				if err != nil {
					return nil, false, err
				}
				out = append(out, ck, cv)
			}
		default:
			ck, err := cloneNode(k, depth+1, budget, visiting)
			if err != nil {
				return nil, false, err
			}
			cv, err := cloneNode(v, depth+1, budget, visiting)
			if err != nil {
				return nil, false, err
			}
			out = append(out, ck, cv)
		}
	}
	return out, true, nil
}

// validateYAMLFlatten verifies that YAML alias and merge-key (<<) expansion
// across the top-level document and every section mapping stays within
// maxYAMLFlattenNodes, recursion depth bounds, and is cycle-free. Callers
// (decodeCleaned, ParsePartial, Load) reject documents that fail this check
// with an explicit error instead of silently losing explicit key tracking.
func validateYAMLFlatten(raw []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) != 1 {
		return nil
	}
	sections, isMap, err := flattenMappingChecked(doc.Content[0], 0)
	if err != nil {
		return err
	}
	if !isMap {
		return nil
	}
	for i := 0; i+1 < len(sections); i += 2 {
		if _, _, err := flattenMappingChecked(sections[i+1], 0); err != nil {
			return err
		}
	}
	return nil
}

// LoadGenerated is Load for a config.yaml a program writes for itself, as the
// embedded backend's (internal/local): keys this version no longer has are
// dropped instead of refusing the file, and returned so the caller can say
// so. Nobody reads the upgrade guide for a file they never wrote. A file a
// person keeps goes through Load, which refuses them.
func LoadGenerated(path string) (Config, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Default(), nil, err
	}
	unknown := unknownKeys(raw)
	if len(unknown) > 0 {
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return Default(), nil, fmt.Errorf("decode %s: %w", path, err)
		}
		for _, key := range unknown {
			section, leaf, ok := strings.Cut(key, ".")
			if !ok {
				delete(doc, section)
			} else if m, isMap := doc[section].(map[string]any); isMap {
				delete(m, leaf)
			}
		}
		if raw, err = yaml.Marshal(doc); err != nil {
			return Default(), nil, err
		}
	}
	cfg, err := loadBytes(path, raw)
	return cfg, unknown, err
}

// decodeCleaned parses YAML after retired keys have been dropped, with
// unknown keys rejected, and legacy quality aliases normalized, without
// running cross-field validation yet. Callers loading a standalone file (Load)
// clamp limits and Validate immediately; callers loading a partial override
// file (LoadPartial) validate after merging with amdl.db and env layers.
func decodeCleaned(path string, raw []byte) (Config, error) {
	cfg := Default()
	if err := validateYAMLFlatten(raw); err != nil {
		return cfg, fmt.Errorf("decode %s: %w", path, err)
	}
	if unknown := unknownKeys(raw); len(unknown) > 0 {
		return cfg, fmt.Errorf("%s: unknown config key(s) %s; removed keys and their replacements are listed in %s",
			path, strings.Join(unknown, ", "), UpgradeGuide)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("decode %s: %w", path, err)
	}
	cfg.Download.QualityPriority = normalizeLegacyQualityPriority(cfg.Download.QualityPriority)
	normalizeCoverSizes(&cfg.Download)
	normalizeMusicVideoOptions(&cfg.Download)
	return cfg, nil
}

// loadBytes is Load for a file already read; path labels its errors. Retired
// keys are dropped first (RetiredKeys).
func loadBytes(path string, raw []byte) (Config, error) {
	raw, _ = dropRetiredKeys(raw)
	cfg, err := decodeCleaned(path, raw)
	if err != nil {
		return cfg, err
	}
	// A file may hold values above the limits (hand edits, files written by an
	// older backend); clamp them instead of refusing to boot. The runtime
	// config API rejects the same values with an explicit error.
	clampCatalogLimits(&cfg.Catalog)
	clampDownloadLimits(&cfg.Download)
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// normalizeLegacyQualityPriority maps retired codec names from older AMDL
// releases ("aac-lc" -> "aac") and removes duplicates introduced by the
// mapping while preserving first-seen order. Unknown names are left untouched
// so Validate still reports them.
func normalizeLegacyQualityPriority(in []string) []string {
	if len(in) == 0 {
		return in
	}
	changed := false
	for _, raw := range in {
		if strings.EqualFold(strings.TrimSpace(raw), "aac-lc") {
			changed = true
			break
		}
	}
	if !changed {
		return in
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		q := strings.TrimSpace(raw)
		if strings.EqualFold(q, "aac-lc") {
			q = "aac"
		}
		if seen[q] {
			continue
		}
		seen[q] = true
		out = append(out, q)
	}
	return out
}

// BackfillClassicAAC inserts "aac-classic" immediately after "aac" when an
// existing quality_priority list already includes Enhanced HLS AAC (or its
// retired "aac-lc" alias) and does not already list "aac-classic". Lists
// without "aac" or already containing "aac-classic" are returned unchanged.
func BackfillClassicAAC(in []string) ([]string, bool) {
	if len(in) == 0 {
		return in, false
	}
	norm := normalizeLegacyQualityPriority(in)
	if slices.Contains(norm, "aac-classic") {
		return in, false
	}
	idx := slices.Index(norm, "aac")
	if idx < 0 {
		return in, false
	}
	out := make([]string, 0, len(norm)+1)
	out = append(out, norm[:idx+1]...)
	out = append(out, "aac-classic")
	out = append(out, norm[idx+1:]...)
	return out, true
}

// unknownKeys returns the dotted keys (or whole sections) in a YAML document
// that Config does not have, sorted. A document that does not parse as a map
// of sections yields nil, leaving the error to the typed decoder.
func unknownKeys(raw []byte) []string {
	if validateYAMLFlatten(raw) != nil {
		return nil
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	known := knownKeys()
	sections := map[string]bool{}
	for key := range known {
		section, _, _ := strings.Cut(key, ".")
		sections[section] = true
	}
	var unknown []string
	for _, section := range slices.Sorted(maps.Keys(doc)) {
		if !sections[section] {
			unknown = append(unknown, section)
			continue
		}
		leaves, ok := doc[section].(map[string]any)
		if !ok {
			continue
		}
		for _, leaf := range slices.Sorted(maps.Keys(leaves)) {
			if key := section + "." + leaf; !known[key] {
				unknown = append(unknown, key)
			}
		}
	}
	return unknown
}

// clampCatalogLimits lowers the Apple request limit (a restart key) loaded from
// disk to its hard process-wide limit.
func clampCatalogLimits(c *CatalogConfig) {
	if c.MaxParallelRequests > maxGlobalPoolLimit {
		c.MaxParallelRequests = maxGlobalPoolLimit
	}
}

// clampDownloadLimits lowers the bounded download settings to their hard
// limits in place, so a file with oversized values still loads.
func clampDownloadLimits(d *DownloadConfig) {
	if d.MaxRunningJobs > maxRunningJobsLimit {
		d.MaxRunningJobs = maxRunningJobsLimit
	}
	if d.MaxParallelDownloads > maxGlobalPoolLimit {
		d.MaxParallelDownloads = maxGlobalPoolLimit
	}
	if d.MaxAttempts > maxAttemptsLimit {
		d.MaxAttempts = maxAttemptsLimit
	}
	if d.ProgressEventIntervalMS > maxProgressEventIntervalMSLimit {
		d.ProgressEventIntervalMS = maxProgressEventIntervalMSLimit
	}
}
