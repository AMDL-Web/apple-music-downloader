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
	DirtyNotice                            // Notice
	DirtyActivity                          // Job.Activity log lines
	DirtyAll       DirtyDomain = (1 << 17) - 1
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
