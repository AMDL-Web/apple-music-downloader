// Pure download overrides for the New download page: the server's download
// defaults (GET config `download`), the quality presets of the submit row
// (Quality: Settings, ALAC, Dolby Atmos then ALAC, AAC, Custom), and
// the DownloadOverrides a submission sends, which holds
// only what differs from the defaults. Everything else is a Settings value
// for every download. Field names, enums and value lists follow
// internal/api/openapi.yaml (DownloadOverrides) and the comments in
// configs/config.example.yaml.

import { fieldByKey } from './settings.js';
import { qualityOverview } from './lookup.js';
import { sameValue } from './settings-draft.js';

// Labels and value lists come from the Settings fields of the same keys
// (lib/settings.js FIELDS), so both pages use one vocabulary.
const settingsOptions = (key) => fieldByKey(`download.${key}`).options;
const CODEC_HINTS = {
  alac: 'Apple Lossless, up to the sample rate and bit depth below',
  aac: 'The native Enhanced HLS AAC stream',
  'aac-classic': 'Classic non-fragmented AAC audio (up to 256 kbps)',
  he: 'High-Efficiency AAC (low bitrate)',
  xhe: 'Extended High-Efficiency AAC (adaptive low bitrate)',
  'aac-binaural': 'Spatial audio rendered for headphones',
  'aac-downmix': 'Spatial audio downmixed to stereo AAC',
  'he-binaural': 'Low-bitrate spatial audio rendered for headphones',
  'he-downmix': 'Low-bitrate spatial audio downmixed to stereo HE-AAC',
  ec3: 'Dolby Atmos in Dolby Digital Plus',
  ac3: 'Dolby Digital surround',
};

/**
 * Codecs of quality_priority, in the order Settings lists them, with
 * Settings' label and a one-line description.
 */
export const CODECS = settingsOptions('quality_priority').map((o) => ({ value: o.value, label: o.label, hint: CODEC_HINTS[o.value] || '' }));
const CODEC_VALUES = CODECS.map((c) => c.value);

/** Selectable values, as in Settings; a server default outside a list is added by choices(). */
export const SAMPLE_RATES = settingsOptions('alac_max_sample_rate').map((o) => o.value);
export const BIT_DEPTHS = settingsOptions('alac_max_bit_depth').map((o) => o.value);
export const MUSIC_VIDEO_QUALITIES = settingsOptions('music_video_quality').map((o) => ({ value: o.value, label: o.label }));
const MV_QUALITY_VALUES = MUSIC_VIDEO_QUALITIES.map((o) => o.value);
export const MUSIC_VIDEO_CODECS = settingsOptions('music_video_codec').map((o) => ({ value: o.value, label: o.label }));
const MV_CODEC_VALUES = MUSIC_VIDEO_CODECS.map((o) => o.value);
export const MUSIC_VIDEO_DYNAMIC_RANGES = settingsOptions('music_video_dynamic_range').map((o) => ({ value: o.value, label: o.label }));
const MV_DYNAMIC_RANGE_VALUES = MUSIC_VIDEO_DYNAMIC_RANGES.map((o) => o.value);
export const MUSIC_VIDEO_AUDIOS = settingsOptions('music_video_audio').map((o) => ({ value: o.value, label: o.label }));
const MV_AUDIO_VALUES = MUSIC_VIDEO_AUDIOS.map((o) => o.value);

/** The documented defaults (configs/config.example.yaml), used for a key the server leaves out. */
export const OPTION_DEFAULTS = Object.freeze({
  quality_priority: ['alac', 'aac', 'aac-classic'],
  codec_alternative: true,
  alac_max_sample_rate: 192000,
  alac_max_bit_depth: 24,
  music_video_quality: '2160p',
  music_video_codec: 'hevc',
  music_video_dynamic_range: 'hdr',
  music_video_audio: 'aac',
});

/** The option keys the page edits, in display order. */
export const OPTION_KEYS = Object.keys(OPTION_DEFAULTS);

const BOOL_KEYS = new Set(OPTION_KEYS.filter((k) => typeof OPTION_DEFAULTS[k] === 'boolean'));

const isPosInt = (v) => Number.isInteger(v) && v > 0;

// Maps retired "aac-lc" to "aac" and collapses duplicates introduced by the
// alias while preserving first-seen order (matching internal/config/load.go).
function normalizeQualityPriority(v, strict = true) {
  if (!Array.isArray(v) || (strict && v.length === 0)) return strict ? null : [];
  const out = [];
  const seen = new Set();
  const explicit = new Set();
  for (const item of v) {
    if (typeof item !== 'string') { if (strict) return null; continue; }
    const trimmed = item.trim();
    if (!trimmed) { if (strict) return null; continue; }
    const legacy = trimmed.toLowerCase() === 'aac-lc';
    const codec = legacy ? 'aac' : trimmed;
    if (strict && (!CODEC_VALUES.includes(codec) || (!legacy && explicit.has(codec)))) return null;
    if (!legacy) explicit.add(codec);
    if (!seen.has(codec)) { seen.add(codec); out.push(codec); }
  }
  return out;
}

function normalizeMVQuality(v) {
  if (typeof v !== 'string') return '';
  const q = v.trim().toLowerCase();
  if (q === 'best' || q === '4k') return '2160p';
  return q;
}

function normalizeMVEnum(v) {
  return typeof v === 'string' ? v.trim().toLowerCase() : '';
}

function normalizeOptionValue(key, v) {
  switch (key) {
    case 'quality_priority':
      return normalizeQualityPriority(v, true);
    case 'music_video_quality':
      return normalizeMVQuality(v);
    case 'music_video_codec':
    case 'music_video_dynamic_range':
    case 'music_video_audio':
      return normalizeMVEnum(v);
    default:
      return v;
  }
}

/** Whether `v` is a valid value for option `key`; lists are checked item by item. */
function validValue(key, v) {
  if (BOOL_KEYS.has(key)) return typeof v === 'boolean';
  switch (key) {
    case 'quality_priority':
      return normalizeQualityPriority(v, true) !== null;
    case 'alac_max_sample_rate':
    case 'alac_max_bit_depth':
      return isPosInt(v);
    case 'music_video_quality':
      return MV_QUALITY_VALUES.includes(normalizeMVQuality(v));
    case 'music_video_codec':
      return MV_CODEC_VALUES.includes(normalizeMVEnum(v));
    case 'music_video_dynamic_range':
      return MV_DYNAMIC_RANGE_VALUES.includes(normalizeMVEnum(v));
    case 'music_video_audio':
      return MV_AUDIO_VALUES.includes(normalizeMVEnum(v));
    default:
      return false;
  }
}

/**
 * The defaults the form starts from: the server's download section where it
 * holds a valid value, the documented default otherwise.
 */
export function optionDefaults(download) {
  const src = download && typeof download === 'object' ? download : {};
  const out = {};
  for (const key of OPTION_KEYS) {
    const raw = src[key];
    if (validValue(key, raw)) {
      const v = normalizeOptionValue(key, raw);
      out[key] = Array.isArray(v) ? v.slice() : v;
    } else {
      const def = OPTION_DEFAULTS[key];
      out[key] = Array.isArray(def) ? def.slice() : def;
    }
  }
  return out;
}

/**
 * The DownloadOverrides for a submission: each option whose value differs
 * from `defaults`. Returns {} when nothing differs.
 */
export function buildOverrides(defaults, values) {
  const out = {};
  for (const key of OPTION_KEYS) {
    const raw = values ? values[key] : undefined;
    if (raw === undefined || !validValue(key, raw)) continue;
    const v = normalizeOptionValue(key, raw);
    const def = defaults ? normalizeOptionValue(key, defaults[key]) : undefined;
    if (sameValue(v, def)) continue;
    out[key] = Array.isArray(v) ? v.slice() : v;
  }
  return out;
}

/**
 * The known option keys of an overrides object with valid values; anything
 * else is dropped. Returns {} for anything that is not an object.
 */
export function sanitizeOverrides(obj) {
  const out = {};
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return out;
  for (const key of OPTION_KEYS) {
    if (key in obj && validValue(key, obj[key])) {
      const v = normalizeOptionValue(key, obj[key]);
      out[key] = Array.isArray(v) ? v.slice() : v;
    }
  }
  return out;
}

/** The form values for `defaults` with `overrides` (sanitized) applied on top. */
export function applyOverrides(defaults, overrides) {
  const clean = sanitizeOverrides(overrides);
  const out = {};
  for (const key of OPTION_KEYS) out[key] = key in clean ? clean[key] : defaults[key];
  return out;
}

/** `list` plus `current` when the server's value is not one of the usual choices. */
export function choices(list, current) {
  if (current === undefined || current === null || list.includes(current)) return list;
  return [...list, current];
}

/** 192000 -> "192 kHz", 44100 -> "44.1 kHz". */
export function rateLabel(hz) {
  const k = hz / 1000;
  return `${Number.isInteger(k) ? k : Math.round(k * 10) / 10} kHz`;
}

/** The keys a quality preset sets: every option key. */
export const QUALITY_KEYS = [
  'quality_priority',
  'codec_alternative',
  'alac_max_sample_rate',
  'alac_max_bit_depth',
  'music_video_quality',
  'music_video_codec',
  'music_video_dynamic_range',
  'music_video_audio',
];

/**
 * The quality presets of the submit row, in menu order. "follow" sends no
 * quality keys; the others set the codec order and fallback and leave the
 * ALAC limits to Settings; "custom" (not listed) is the edited values.
 */
export const PRESETS = [
  { id: 'follow', label: 'Quality: Settings', values: {} },
  { id: 'lossless', label: 'ALAC (lossless)', values: { quality_priority: ['alac', 'aac', 'aac-classic'], codec_alternative: true } },
  { id: 'atmos', label: 'Dolby Atmos, then ALAC', values: { quality_priority: ['ec3', 'alac', 'aac', 'aac-classic'], codec_alternative: true } },
  { id: 'aac', label: 'AAC', values: { quality_priority: ['aac', 'aac-classic', 'he'], codec_alternative: true } },
];

const pickQuality = (obj) => {
  const out = {};
  for (const key of QUALITY_KEYS) if (obj && key in obj) out[key] = obj[key];
  return out;
};

/**
 * The option values a submission resolves to: `defaults` (the server's,
 * optionDefaults), the preset's quality keys on top ("custom": the quality
 * keys of `custom`; an unknown preset follows Settings).
 */
export function presetValues(defaults, preset, custom = null) {
  const found = PRESETS.find((p) => p.id === preset);
  const quality = preset === 'custom' ? pickQuality(custom) : found ? found.values : {};
  return applyOverrides(defaults, quality);
}

/** The DownloadOverrides for a preset: only the keys whose values differ from `defaults`. */
export function presetOverrides(defaults, preset, custom = null) {
  return buildOverrides(defaults, presetValues(defaults, preset, custom));
}

const SHORT = { alac: 'ALAC', ec3: 'Dolby Atmos', ac3: 'Dolby Digital', aac: 'AAC', 'aac-classic': 'AAC Classic', 'aac-lc': 'AAC-LC', he: 'HE-AAC', xhe: 'xHE-AAC', 'aac-binaural': 'AAC binaural', 'aac-downmix': 'AAC downmix', 'he-binaural': 'HE-AAC binaural', 'he-downmix': 'HE-AAC downmix', h264: 'H.264', avc: 'H.264', hevc: 'HEVC', h265: 'HEVC', m4v: 'M4V' };
const LONG = { ...SHORT, alac: 'ALAC (lossless)' };

/** A codec's short name ("Dolby Atmos"), as Settings and the record drawer say it; `long` spells ALAC as "ALAC (lossless)". */
export const codecName = (value, long = false) => (long ? LONG : SHORT)[value] || value;

const limits = (v) => `up to ${v.alac_max_bit_depth}-bit / ${rateLabel(v.alac_max_sample_rate)}`;

/**
 * What a set of option values asks for, in words: the codecs in order, ALAC
 * with its limits ("Dolby Atmos, then ALAC (lossless) up to 24-bit / 192
 * kHz"), the card's Quality line. Without the fallback only the first codec
 * counts.
 */
export function qualityText(values) {
  const list = normalizeQualityPriority(values?.quality_priority, false);
  const active = list.length ? list : ['alac'];
  const used = values && values.codec_alternative === false ? active.slice(0, 1) : active;
  const parts = used.map((c) => (c === 'alac' ? `${codecName(c, true)} ${limits(values)}` : codecName(c, true)));
  const text = parts.join(', then ');
  return used.length < active.length ? `${text} only` : text;
}

/** The menu item of the custom values: "Custom: Dolby Atmos, ALAC". */
export function customLabel(custom) {
  const list = normalizeQualityPriority(custom?.quality_priority, false);
  return list.length ? `Custom: ${list.map((c) => codecName(c)).join(', ')}` : 'Custom';
}

/**
 * A warning for the Will download line once the qualities of a link are
 * known (lib/lookup.js qualityOverview slots): the first codec of `values`
 * offered by no track ("Dolby Atmos not offered") or by some only ("Dolby
 * Atmos on 3 of 12 tracks"); '' when every track offers it.
 */
export function probeWarning(values, slots) {
  const first = normalizeQualityPriority(values?.quality_priority, false)[0] || '';
  const slot = (Array.isArray(slots) ? slots : []).find((s) => s.id === first);
  if (!slot || slot.tracks === slot.total) return '';
  const name = codecName(first);
  return slot.tracks === 0 ? `${name} not offered` : `${name} on ${slot.tracks} of ${slot.total} tracks`;
}

/** Legacy export kept for compatibility; current probes enumerate aac and aac-classic explicitly. */
export const AAC_LC = 'AAC-LC, 256 kbps';

/**
 * What a link will download once its qualities are known (`slots`,
 * lib/lookup.js qualityOverview): the first codec of `values` some track
 * offers (only the first without the fallback), with the best format the
 * probe saw, else AAC_LC through the fallback, or nothing without it; plus
 * probeWarning. Returns {text, warning}.
 */
const VIDEO_SLOT_IDS = new Set(['4k', '1080p', '720p', '480p', 'sd', 'h264', 'hevc', 'video']);

// Matches amcore-hiro-go/classic.OrderClassicAssets preference order so the
// preview predicts the exact tier the backend selects when the asked tier is absent.
const VIDEO_FALLBACK_ORDER = {
  best: ['4k', '2160p', '1080p', '720p', '480p', 'sd'],
  '2160p': ['4k', '2160p', '1080p', '720p', '480p', 'sd'],
  '4k': ['4k', '2160p', '1080p', '720p', '480p', 'sd'],
  '1080p': ['1080p', '720p', '480p', 'sd'],
  '720p': ['720p', '1080p', '480p', 'sd'],
  '480p': ['480p', 'sd', '720p', '1080p'],
  sd: ['sd', '480p', '720p', '1080p'],
};

function pickVideoSlot(want, offered) {
  const order = VIDEO_FALLBACK_ORDER[want] || VIDEO_FALLBACK_ORDER['2160p'];
  for (const id of order) {
    const hit = offered.find((s) => s.id === id);
    if (hit) return hit;
  }
  return offered[0];
}

function probedSpec(hit) {
  const parts = hit.best ? hit.best.split(' · ').filter(Boolean) : [];
  return parts.find((p) => /\d+-bit\b/i.test(p)) || parts.find((p) => /\bkbps\b/i.test(p)) || parts[0] || '';
}

export function probedQuality(values, slots) {
  const list = normalizeQualityPriority(values?.quality_priority, false);
  const tried = values && values.codec_alternative === false ? list.slice(0, 1) : list;
  const offered = (Array.isArray(slots) ? slots : []).filter((s) => s.tracks > 0);
  if (offered.length > 0 && offered.every((s) => VIDEO_SLOT_IDS.has(s.id) || s.codec === 'h264' || s.codec === 'hevc')) {
    const want = normalizeMVQuality(values && values.music_video_quality) || '2160p';
    const picked = pickVideoSlot(want, offered);
    const codec = picked.codec ? codecName(picked.codec) : '';
    const detail = [codec, picked.best].filter(Boolean).join(', ');
    const text = detail && !String(picked.label || '').toLowerCase().includes(detail.toLowerCase()) ? `${picked.label || picked.id} (${detail})` : picked.label || detail || picked.id;
    const warning = want !== '2160p' && picked.id !== want ? `${want} not offered` : '';
    return { text, warning };
  }
  let text = 'nothing';
  for (const c of tried) {
    const hit = offered.find((s) => s.id === c);
    if (hit) {
      const best = probedSpec(hit);
      text = `${codecName(hit.id, true)}${best ? `, ${best}` : ''}`;
      break;
    }
  }
  return { text, warning: probeWarning(values, slots) };
}

/**
 * The dock's quality line. When the qualities of every link to be sent were
 * read and agree, what each row's Will download line says ("Will download:
 * ALAC (lossless), 16-bit / 44.1 kHz"); else what the choice asks for, said
 * as an ask ("Asks for ALAC (lossless) up to 24-bit / 192 kHz"): a ceiling,
 * not what a link has. `probed` holds each link's probedQuality, null while
 * unread.
 */
export function dockQuality(values, probed) {
  if (!values) return '';
  const texts = new Set(probed.map((p) => (p ? p.text : null)));
  if (probed.length && !texts.has(null) && texts.size === 1) return `Will download: ${[...texts][0]}`;
  return `Asks for ${qualityText(values)}`;
}

/**
 * What a link will download, for its row and the dock: strictly from its
 * probed qualities (`probe`, the QualityResponse); returns null until probed.
 */
export function linkQuality(values, probe, preview) {
  if (!values || !probe) return null;
  const slots = qualityOverview(probe);
  if (preview?.type === 'music-video') {
    return slots.some((s) => s.tracks > 0) ? probedQuality(values, slots) : null;
  }
  return probedQuality(values, slots);
}
