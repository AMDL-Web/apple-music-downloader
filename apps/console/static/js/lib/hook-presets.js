// The hooks editor's rules: the events and job types a hook runs on, how
// the sheet's choices combine, and the write it sends. The services (the
// presets) and the requests they make are the backend's: GET
// /api/v1/hooks/presets describes each one's fields, and PUT
// /api/v1/hooks/{name} takes {preset, values} and builds the request.
// Pure, so node --test covers it.

/** The download lifecycle events a hook runs on, in the editor's order. */
export const HOOK_EVENTS = [
  { id: 'job_finished', label: 'Finished' },
  { id: 'job_failed', label: 'Failed' },
  { id: 'job_cancelled', label: 'Cancelled' },
  { id: 'job_queued', label: 'Queued' },
];

/** The non-job system alert events a hook can subscribe to, in the editor's order. */
export const HOOK_SYSTEM_EVENTS = [
  { id: 'account_auth_failed', label: 'Account auth' },
  { id: 'library_sync_failed', label: 'Library sync' },
  { id: 'disk_check_issues', label: 'Disk check' },
];

/** Every known hook event in display order. */
export const ALL_HOOK_EVENTS = [...HOOK_EVENTS, ...HOOK_SYSTEM_EVENTS];

const DOWNLOAD_EVENT_IDS = new Set(HOOK_EVENTS.map((e) => e.id));
const KNOWN_EVENT_IDS = new Set(ALL_HOOK_EVENTS.map((e) => e.id));

/** The job types a hook can be limited to, in the editor's order. */
export const HOOK_TYPES = [
  { id: 'song', label: 'Songs' },
  { id: 'album', label: 'Albums' },
  { id: 'playlist', label: 'Playlists' },
  { id: 'artist', label: 'Artists' },
  { id: 'station', label: 'Stations' },
  { id: 'music-video', label: 'Music videos' },
];

/** The preset kinds GET /hooks/presets names, in the editor's order, with their headings. */
export const PRESET_KINDS = [
  { id: 'notify', label: 'Notify' },
  { id: 'library', label: 'Refresh a library' },
  { id: 'custom', label: 'Other' },
];

/** The presets of GET /hooks/presets grouped by kind, kinds in the editor's order (an unknown kind goes last). */
export function presetGroups(presets) {
  const list = Array.isArray(presets) ? presets : [];
  const known = PRESET_KINDS.map((k) => ({ ...k, presets: list.filter((p) => p.kind === k.id) }));
  const other = list.filter((p) => !PRESET_KINDS.some((k) => k.id === p.kind));
  if (other.length) known[known.length - 1] = { ...known[known.length - 1], presets: [...known[known.length - 1].presets, ...other] };
  return known.filter((g) => g.presets.length);
}

/** Balanced column count (up to 3) for a preset group's button grid: 1 -> 1, 2 or 4 -> 2 (avoids a 3+1 orphan row), else 3. */
export function presetGridCols(count) {
  if (count <= 1) return 1;
  if (count === 2 || count === 4) return 2;
  return 3;
}

/** The values a preset's fields start with: a choice field its default (else its first choice), the rest empty. */
export function presetValues(preset) {
  const out = {};
  for (const f of (preset && preset.fields) || []) {
    out[f.key] = Array.isArray(f.choices) && f.choices.length ? (f.choices.includes(f.default) ? f.default : f.choices[0]) : '';
  }
  return out;
}

/** The first required field left empty, as the backend would name it ("Topic is needed"), or ''. */
export function missingValue(preset, values) {
  for (const f of (preset && preset.fields) || []) {
    const v = values[f.key] === undefined || values[f.key] === null ? '' : String(values[f.key]);
    if (!f.optional && !f.default && (f.multiline ? v : v.trim()) === '') return `${f.label} is needed`;
  }
  return '';
}

/** The preset id a webhook was made from, as GET /hooks names it; 'custom' when it names none. */
export const entryPreset = (entry) => (entry && entry.preset) || 'custom';

/**
 * What a webhook calls, for the line under its name: "Plex · nas:32400", or
 * the host alone for a custom one or one named after its service. `presets`
 * gives the names; without them the host alone.
 */
export function webhookTarget(entry, presets) {
  const host = String(entry.origin || '').replace(/^https?:\/\//, '');
  const id = entryPreset(entry);
  const p = Array.isArray(presets) ? presets.find((x) => x.id === id) : null;
  if (!p || id === 'custom' || String(entry.name).toLowerCase() === p.name.toLowerCase()) return host;
  return `${p.name} · ${host}`;
}

/**
 * The events after a click on `id`: a queued download cannot combine with
 * terminal download events, while system events and unknown future event IDs
 * stay independent.
 */
export function toggleEvent(events, id) {
  const list = Array.isArray(events) ? events : [];
  const on = !list.includes(id);
  let next = list.filter((e) => e !== id);
  if (on && DOWNLOAD_EVENT_IDS.has(id)) {
    if (id === 'job_queued') {
      next = next.filter((e) => !DOWNLOAD_EVENT_IDS.has(e));
    } else {
      next = next.filter((e) => e !== 'job_queued');
    }
  }
  if (on) next.push(id);
  const ordered = ALL_HOOK_EVENTS.map((e) => e.id).filter((e) => next.includes(e));
  const unknown = next.filter((e) => !KNOWN_EVENT_IDS.has(e));
  return [...ordered, ...unknown];
}

/** The job types after a click on `id` ('all' clears them); all five is the same as none: every type. */
export function toggleType(types, id) {
  if (id === 'all') return [];
  const next = types.includes(id) ? types.filter((t) => t !== id) : [...types, id];
  const ordered = HOOK_TYPES.map((t) => t.id).filter((t) => next.includes(t));
  return ordered.length === HOOK_TYPES.length ? [] : ordered;
}

/** The job types a hook is limited to in words, "" for all of them. */
export function typesLabel(types) {
  const list = Array.isArray(types) ? types : [];
  if (list.length === 0 || HOOK_TYPES.every((t) => list.includes(t.id))) return '';
  return HOOK_TYPES.filter((t) => list.includes(t.id))
    .map((t) => t.label)
    .join(', ');
}

/** base, or base-2, base-3… when an entry has it. */
export function freeName(base, entries) {
  const taken = (n) => entries.some((e) => e.name === n);
  let name = base;
  for (let i = 2; taken(name); i++) name = `${base}-${i}`;
  return name;
}

/**
 * The WebhookWrite the sheet sends, or {error}. `draft`: {name, editing
 * (the entry's name, '' when adding), replace, preset (the descriptor
 * picked), values, events, types}. A new hook carries {preset, values} and
 * enabled; one pointed anew (replace) {preset, values}; an edit only its
 * events and job types, so the address and keys stay as they are.
 * job_types is always sent, [] for all.
 */
export function hookWrite(draft, entries) {
  let name = draft.editing;
  if (!name) {
    name = String(draft.name || '').trim();
    if (!name) return { error: 'Name is needed' };
    if (freeName(name, entries) !== name) return { error: `A hook is named ${name}` };
  }
  const rawEvents = Array.isArray(draft.events) ? draft.events : [];
  const known = ALL_HOOK_EVENTS.map((e) => e.id).filter((e) => rawEvents.includes(e));
  const unknown = rawEvents.filter((e) => !KNOWN_EVENT_IDS.has(e));
  const events = [...known, ...unknown];
  if (events.length === 0) return { error: 'Pick when it runs' };
  const body = {
    events,
    job_types: HOOK_TYPES.map((t) => t.id).filter((t) => draft.types.includes(t)),
    skip_empty: Boolean(draft.skipEmpty),
  };
  const isLibrary = Boolean(draft.isLibrary || (draft.preset && draft.preset.kind === 'library'));
  if (isLibrary && draft.debounce !== undefined) {
    const rawDeb = String(draft.debounce).trim();
    let sec = 0;
    if (rawDeb !== '') {
      if (!/^\d+$/.test(rawDeb)) return { error: 'Debounce must be 0–120 seconds' };
      sec = Number(rawDeb);
      if (sec < 0 || sec > 120) return { error: 'Debounce must be 0–120 seconds' };
    }
    body.debounce_seconds = sec;
  }
  if (!draft.editing || draft.replace) {
    if (!draft.preset) return { error: 'Pick a service' };
    const missing = missingValue(draft.preset, draft.values);
    if (missing) return { error: missing };
    const values = {};
    for (const f of draft.preset.fields || []) {
      const v = draft.values[f.key] === undefined || draft.values[f.key] === null ? '' : String(draft.values[f.key]);
      values[f.key] = f.multiline ? v : v.trim();
    }
    Object.assign(body, { preset: draft.preset.id, values });
    if (!draft.editing) body.enabled = true;
  }
  return { name, body };
}

/** `hooks` (a HooksResponse) with `entry` in place of the one of its name, or appended. */
export function withEntry(hooks, entry) {
  const entries = hooks && Array.isArray(hooks.entries) ? hooks.entries : [];
  const at = entries.findIndex((e) => e.name === entry.name);
  const next = at < 0 ? [...entries, entry] : entries.map((e, i) => (i === at ? entry : e));
  return { enabled: Boolean(hooks && hooks.enabled), entries: next };
}

/** `hooks` without the entry named `name`. */
export function withoutEntry(hooks, name) {
  const entries = hooks && Array.isArray(hooks.entries) ? hooks.entries : [];
  return { enabled: Boolean(hooks && hooks.enabled), entries: entries.filter((e) => e.name !== name) };
}
