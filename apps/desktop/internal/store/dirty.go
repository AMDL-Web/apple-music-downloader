package store

import "amdl/internal/domain"

// DirtyDomain identifies which domain(s) of Store changed since the last
// TakeDirty call so UI layers wake only affected reactive subtrees.
type DirtyDomain uint32

const (
	DirtyJobs      DirtyDomain = 1 << iota // Job progress, items, recomputed fields
	DirtyJobStatus                         // Job list membership, Status, QueueOrder, Counts, Selection, DetailID, move, Loaded
	DirtyQueue                             // Queue lists, counts, Summary, Adds, Loaded
	DirtyRecords                           // Records.marks / gone
	DirtySummary                           // Summary() derived from Jobs/Counts
	DirtyConn                              // Conn, ConnChanged, LastLive
	DirtySearch                            // Search results, Term, Status, Focus, Region, Starting, More
	DirtyArtist                            // Search.Artist
	DirtyAlbum                             // Search.Album (AlbumPage, Run, items)
	DirtyOmni                              // Omni (Text, Links, Submitting, Result)
	DirtyLibrary                           // Library (Apple, AppleSync, Kept, Marks, Added, Bulk)
	DirtyServer                            // Server (Health, System, Wrapper, Accounts, Stats, Sync, Hooks, StorageProbe, AccountSubs, DeviceSlots, accountOps)
	DirtyConfig                            // Config (Values, Saving, Failed, Refused, Probes, Reload*, Restart*, PendingRestart, LockedKeys)
	DirtyLogin                             // Login (LoginID, Busy, Err, Code)
	DirtyHooks                             // HookTests, Server.Hooks
	DirtyRules                             // Server.Rules, Server.RuleCatalog
	DirtyNotice                            // Notice
	DirtyActivity                          // Job.Activity log lines
	DirtyThemes                            // Themes (Active, Custom, Loading, Saving, Uploading, Err)
	DirtyDRM                               // DRM (Credentials, Capabilities, Loading, Importing, Verifying, Err)
	DirtyCloudLibrary
	DirtyRecognize
	DirtyReplay
	DirtyAll DirtyDomain = (1 << 23) - 1
)

// ItemKey identifies a single track item within a job.
type ItemKey struct {
	JobID  string
	ItemID string
}

// DirtyDelta summarizes all store domains and entity keys mutated since the
// previous TakeDirty call.
type DirtyDelta struct {
	Domains DirtyDomain
	Jobs    map[string]struct{}
	Items   map[ItemKey]struct{}
	Records map[domain.ResourceRef]struct{}
	AllJobs bool // true after ApplySnapshot or reset (entity maps should refresh/prune)
	Reset   bool // true after Store.reset()
}

func (s *Store) markDirty(d DirtyDomain) {
	s.dirty.Domains |= d
}

// MarkDirty records d in the pending dirty mask for the next SyncStore pass.
func (s *Store) MarkDirty(d DirtyDomain) { s.markDirty(d) }

func (s *Store) markJobDirty(id string) {
	s.dirty.Domains |= DirtyJobs | DirtySummary
	if id != "" {
		if s.dirty.Jobs == nil {
			s.dirty.Jobs = map[string]struct{}{}
		}
		s.dirty.Jobs[id] = struct{}{}
	}
}

func (s *Store) markItemDirty(jobID, itemID string) {
	s.dirty.Domains |= DirtyJobs | DirtySummary
	if jobID != "" {
		if s.dirty.Jobs == nil {
			s.dirty.Jobs = map[string]struct{}{}
		}
		s.dirty.Jobs[jobID] = struct{}{}
		if itemID != "" {
			if s.dirty.Items == nil {
				s.dirty.Items = map[ItemKey]struct{}{}
			}
			s.dirty.Items[ItemKey{JobID: jobID, ItemID: itemID}] = struct{}{}
		}
	}
}

func (s *Store) markRecordDirty(ref domain.ResourceRef) {
	s.dirty.Domains |= DirtyRecords
	if ref.ID != "" {
		if s.dirty.Records == nil {
			s.dirty.Records = map[domain.ResourceRef]struct{}{}
		}
		s.dirty.Records[ref] = struct{}{}
	}
}

// Empty reports whether d contains no dirty domains, entity keys, or reset flags.
func (d DirtyDelta) Empty() bool {
	return d.Domains == 0 && !d.AllJobs && !d.Reset && len(d.Jobs) == 0 && len(d.Items) == 0 && len(d.Records) == 0
}

// Merge folds other into d so multiple Store ticks deferred while hidden flush
// together without losing entity-level dirty keys.
func (d *DirtyDelta) Merge(other DirtyDelta) {
	d.Domains |= other.Domains
	d.AllJobs = d.AllJobs || other.AllJobs
	d.Reset = d.Reset || other.Reset
	if len(other.Jobs) > 0 && !d.AllJobs {
		if d.Jobs == nil {
			d.Jobs = make(map[string]struct{}, len(other.Jobs))
		}
		for id := range other.Jobs {
			d.Jobs[id] = struct{}{}
		}
	}
	if len(other.Items) > 0 {
		if d.Items == nil {
			d.Items = make(map[ItemKey]struct{}, len(other.Items))
		}
		for k := range other.Items {
			d.Items[k] = struct{}{}
		}
	}
	if len(other.Records) > 0 {
		if d.Records == nil {
			d.Records = make(map[domain.ResourceRef]struct{}, len(other.Records))
		}
		for ref := range other.Records {
			d.Records[ref] = struct{}{}
		}
	}
}

// TakeDirty returns all changes accumulated since the previous TakeDirty call
// and resets the store's dirty tracker. Call on the UI thread.
func (s *Store) TakeDirty() DirtyDelta {
	d := s.dirty
	s.dirty = DirtyDelta{}
	return d
}

// DirtyMask returns the current accumulated DirtyDomain mask without clearing
// it (used by tests to assert dirty-tracking completeness).
func (s *Store) DirtyMask() DirtyDomain {
	return s.dirty.Domains
}
