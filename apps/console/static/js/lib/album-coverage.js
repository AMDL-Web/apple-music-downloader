// The record's effective wanted count already excludes withheld tracks.
// A selection needs the catalog denominator, even when its run has ended.
export function albumTotal(r) {
  if (r.wanted_all !== false) return r.tracks_wanted || 0;
  if (!(r.release_track_count > 0)) return 0;
  return Math.max(r.tracks_wanted || 0, r.tracks_done || 0, r.release_track_count - (r.withheld_count || 0));
}

export function canExpand(r) {
  return r?.wanted_all === false && (!albumTotal(r) || albumTotal(r) > (r.tracks_done || 0));
}

// A completed run may have left outstanding tracks even on a whole
// album. Only a selection needs the action that expands its scope.
export const partialCoverage = (r) => r && (canExpand(r) || albumTotal(r) > (r.tracks_done || 0));

export const coverageText = (r) => `${r.tracks_done || 0} of ${albumTotal(r) || '—'}`;

export const partialView = (r) => ({ icon: 'circle-dashed', role: 'neutral', label: coverageText(r) });
