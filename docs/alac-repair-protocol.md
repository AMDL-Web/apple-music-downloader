# ALAC Remote Lossless Repair Protocol (v2)

> Type: reference

AMDL supports an optional, vendor-neutral HTTP protocol (`protocol_version: "v2"`) for
restoring Apple Music server-side ALAC escape-frame tail damage losslessly. The feature is
disabled by default, pre-fills `https://repair.amdl.dev` as the default endpoint (any
compatible self-hosted `http://` or `https://` endpoint can be configured instead), and uses a
**zero-trust challenge-response verification flow** so the client independently verifies
master identity before writing a single byte to disk.

## Why a Challenge-Response Protocol

Apple Music's server-side ALAC packager occasionally overwrites the final 4 bytes of an
uncompressed escape frame (`notCompressed = 1`), clobbering 23 bits of the last stereo PCM
sample along with the 3-bit `TYPE_END` element and 6 zero pad bits. Because ALAC carries no
frame CRC or whole-track PCM MD5, a client cannot prove locally that arbitrary replacement
samples came from the exact same lossless master.

Under the v2 protocol, the client sends only small per-frame local alignment anchors and a
random 16-byte `challenge_nonce`. The server must prove possession of a bit-identical
reference master around every damaged frame by returning a salted `proof_sha256` digest over
the intact surrounding PCM samples.

## Endpoints

A compatible service implements two endpoints under its configured base URL (for example
`https://repair.example.com`). Any internal diagnostics or administrative routes should not
be exposed publicly on the same endpoint.

### `GET /v2/health`

Connectivity and protocol probe invoked by **Test** in Settings
(`POST /api/v1/config/test-network` with `target: "alac_repair_remote"`).

- **Request headers**:
  - `Accept: application/json`
  - `User-Agent: amdl-alac-repair/v2`
  - `Authorization: Bearer <token>` (optional, sent only when `download.alac_repair_remote_token` is non-empty)
- **Success**: HTTP `200` with JSON (capped at 64 KiB):

```json
{"protocol_version": "v2", "status": "ok"}
```

- `protocol_version` must equal `"v2"`. `status` must be `"ok"` (or omitted/empty); any
  other non-empty status value causes the probe to fail.
- **Auth failure**: HTTP `401` or `403`.

### `POST /v2/repair`

Requests lossless replacement samples for one damaged ALAC track.

#### Request Headers

- `Content-Type: application/json`
- `Accept: application/json`
- `User-Agent: amdl-alac-repair/v2`
- `Authorization: Bearer <token>` (optional, sent only when `download.alac_repair_remote_token` is non-empty)

#### Request Body

```json
{
  "protocol_version": "v2",
  "challenge_nonce": "0123456789abcdef0123456789abcdef",
  "track": {
    "isrc": "JPU902400123",
    "upc": "00602412345678",
    "title": "Track Title",
    "artist": "Artist Name",
    "album": "Album Title",
    "album_artist": "Album Artist",
    "track_number": 1,
    "disc_number": 1,
    "duration_ms": 187107,
    "bit_depth": 16,
    "sample_rate": 44100,
    "channels": 2,
    "total_samples": 8251430,
    "concealed": false
  },
  "frames": [
    {
      "pkt0": 996,
      "target_sample": 4083711,
      "frame_samples": 4096,
      "orig_l": -11000,
      "orig_r": 8192,
      "anchor_offset": -2052,
      "anchor_len": 64,
      "anchor_pcm_b64": "<base64 interleaved signed int32_le>",
      "ctx_left": 4096,
      "ctx_right": 4096,
      "ctx_excluded_rel": [0]
    }
  ]
}
```

##### Top-Level Fields

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `protocol_version` | string | yes | Always `"v2"`. |
| `challenge_nonce` | string | yes | 32 lowercase hex characters encoding 16 cryptographically random bytes generated per request. |
| `track` | object | yes | Track audio format and identifying metadata. |
| `frames` | array | yes | Non-empty list of damaged ALAC escape frames to repair. Servers may enforce an upper bound (for example 64 frames per request). |

##### `track` Object

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `isrc` | string | yes | Canonical 12-character uppercase ISRC with hyphens stripped (e.g. `"JPU902400123"`). AMDL skips remote repair for tracks without a valid ISRC. |
| `upc` | string | no | Album UPC / barcode when known (`omitempty`). |
| `title` | string | no | Track title (`omitempty`). |
| `artist` | string | no | Track artist (`omitempty`). |
| `album` | string | no | Album title (`omitempty`). |
| `album_artist` | string | no | Album artist (`omitempty`). |
| `track_number` | integer | no | 1-based track number (`omitempty`). |
| `disc_number` | integer | no | 1-based disc number (`omitempty`). |
| `duration_ms` | integer | yes | Track duration in milliseconds. |
| `bit_depth` | integer | yes | Native PCM bit depth (`16` or `24`). |
| `sample_rate` | integer | yes | Sample rate in Hz (for example `44100`, `48000`, `96000`, `192000`). |
| `channels` | integer | yes | Channel count (`1` or `2`; Apple's tail-overwrite defect affects stereo tracks, so AMDL currently requests repair for 2-channel ALAC). |
| `total_samples` | integer | yes | Total PCM sample frames in the track. |
| `concealed` | boolean | no | Present as `true` when the local file previously underwent local acoustic concealment (`download.alac_escape_repair: "conceal"`), indicating `orig_l` / `orig_r` are concealed rather than raw overwritten bytes (`omitempty`). |

##### `frames[]` Elements

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `pkt0` | integer | yes | 0-based ALAC packet index of the damaged escape frame. |
| `target_sample` | integer | yes | 0-based PCM sample frame index of the damaged final sample in packet `pkt0`. |
| `frame_samples` | integer | yes | Number of PCM sample frames in packet `pkt0` (typically `4096`). |
| `orig_l` | int32 | yes | Decoded left-channel sample value at `target_sample` before repair, sign-extended to signed 32-bit integer. |
| `orig_r` | int32 | yes | Decoded right-channel sample value at `target_sample` before repair, sign-extended to signed 32-bit integer (`0` for mono). |
| `anchor_offset` | integer | yes | Signed sample offset from `target_sample` to the first sample of `anchor_pcm_b64` (typically negative, e.g. `-2052`). |
| `anchor_len` | integer | yes | Number of PCM sample frames in `anchor_pcm_b64` (default `64`, minimum `16`). |
| `anchor_pcm_b64` | string | yes | Standard Base64 of `anchor_len * track.channels` interleaved signed 32-bit little-endian integers (`int32_le`), sign-extended from `track.bit_depth`. |
| `ctx_left` | integer | yes | Number of intact samples immediately preceding `target_sample` included in the proof window (default up to `4096`, clamped within `[0, total_samples)`). |
| `ctx_right` | integer | yes | Number of intact samples immediately following `target_sample` included in the proof window (default up to `4096`, clamped within `[0, total_samples)`). |
| `ctx_excluded_rel` | int[] | yes | Sorted relative sample offsets from `target_sample` excluded from the proof digest. Always contains at least `[0]` (the damaged sample itself) plus any other damaged sample falling inside `[-ctx_left, +ctx_right]`. |

#### Sample Alignment (`lag`) & Proof Hash Formula

A reference lossless master from another distribution source may carry a small constant
integer sample offset `lag` relative to the client track. For each frame (or cluster of
nearby frames), the server searches its reference PCM near
`expected_anchor = target_sample + anchor_offset` for a bit-exact match of `anchor_pcm_b64`,
giving `lag = ref_anchor - expected_anchor`. All clusters in a track must share the same
constant `lag`, and the closed verification interval `[ref_target - ctx_left, ref_target + ctx_right]`
(where `ref_target = target_sample + lag`) must lie within `[0, ref_total_samples - 1]`.

For every requested frame, both server and client compute `proof_sha256` as 64 lowercase hex
characters:

```text
proof_sha256 = SHA-256(
    raw_nonce_16B           // 16 decoded bytes of challenge_nonce
 || uint32_le(pkt0)         // 0-based ALAC packet index
 || uint32_le(ctx_left)     // samples before target_sample
 || uint32_le(ctx_right)    // samples after target_sample
 || intact_pcm_le           // interleaved signed int32_le for every rel in
                            // [-ctx_left, +ctx_right] not listed in ctx_excluded_rel
                            // (rel == 0 is always excluded)
)
```

#### Response Body

All JSON responses are capped at **64 KiB**. Unknown extra response fields are ignored by
AMDL, and servers should keep responses strictly vendor-neutral without exposing internal
upstream domains, URLs, or stack traces.

##### Matched (`HTTP 200`)

```json
{
  "protocol_version": "v2",
  "request_id": "req_01...",
  "status": "matched",
  "patches": [
    {
      "pkt0": 996,
      "target_sample": 4083711,
      "l": -10959,
      "r": -19368,
      "proof_sha256": "..."
    }
  ]
}
```

Each entry in `patches[]` contains:

- `pkt0` (integer, required): must cover every requested `pkt0` exactly once with no extras.
- `target_sample` (integer, optional): when non-zero, AMDL verifies exact equality with the
  requested `frames[i].target_sample`.
- `l`, `r` (int32, required): replacement PCM sample values at `ref_target`, within the
  signed range of `track.bit_depth`.
- `proof_sha256` (string, required): 64-character hex digest matching the client's local
  computation (compared in constant time, case-insensitive).

##### Non-Matched (`HTTP 200`)

When no verified patch can be produced for a valid request, the server answers `HTTP 200`
with `protocol_version: "v2"`, optional `request_id`, a non-matched `status`, and an
optional vendor-neutral `reason`:

- `"not_found"` — no matching reference master is available.
- `"master_mismatch"` — a candidate reference exists, but anchor alignment, lag consistency,
  context bounds, or surviving high bits did not match.
- `"unsupported"` — the track spec or request geometry is unsupported.

AMDL leaves the file untouched and falls back to `download.alac_escape_repair`.

##### Error Responses (`HTTP 4xx` / `5xx`)

- `HTTP 400` (`status: "bad_request"`): malformed JSON, wrong `protocol_version`, invalid
  `challenge_nonce`, or invalid frame fields.
- `HTTP 401` / `403`: missing or invalid Bearer token (`ErrUnauthorized`).
- `HTTP 500` / `502` / `503` (`status: "error"` or `"internal_error"`): transient service
  failure. Servers should return a generic `reason` / `error` (such as
  `"reference service temporarily unavailable"`). AMDL records the failure in logs and
  activity entries, surfaces it in on-demand repair UI, and falls back locally during
  downloads without aborting the track.

## Client-Side Zero-Trust Verification Gates

AMDL never trusts a server response blindly. Every returned patch must pass four local
checks before modifying the file:

1. **Frame & bit-depth bounds**: every requested `pkt0` is present once, no unrequested
   packet is included, any non-zero `target_sample` matches, and `(l, r)` fall within the
   signed 16-bit (`[-32768, 32767]`) or 24-bit (`[-8388608, 8388607]`) integer range.
2. **Cryptographic `proof_sha256`**: the client independently recomputes `proof_sha256`
   using its local decoded neighborhood PCM and the per-request `challenge_nonce`, proving
   bit-identical master alignment across the entire surrounding window.
3. **Surviving high-bit mask**: Apple's tail overwrite preserves the undamaged upper bits
   of the final sample before the 16-byte CBCS boundary (all 24 bits of `L` plus the sign
   bit of `R` in 24-bit stereo; the top 9 bits of `L` in 16-bit stereo). Any mismatch
   against the surviving local bits is rejected immediately (this invariant holds even if
   the file was previously locally concealed).
4. **Local acoustic sanity & atomic post-patch write**: a bilateral VAR(16) / AR(24)
   predictor rejects extreme impulse outliers. Verified patches are applied to an atomic
   temporary file with zero `mdat` shift, preserving modification time on in-place library
   repairs, and re-decoded locally to confirm only the damaged tail sample changed. When all
   known damaged frames on the track are provably covered:
   - `download.alac_repair_remote_mark: "repaired"` (default) removes `AlacBroken` and writes
     a vendor-neutral `AlacRepaired` tag recording frame count, positions, `verified=proof_sha256`,
     normalized endpoint host `via=<host>`, timestamp, and `by=amdl`.
   - `download.alac_repair_remote_mark: "clear"` removes `AlacBroken` and clears the DB
     damage record without writing `AlacRepaired`.
   - If only a subset of damaged frames could be verified (partial repair), AMDL keeps
     `AlacBroken` and preserves persisted damage records.

If any check fails, the network times out, or the server reports a mismatch, AMDL leaves
the file intact and falls back transparently to the configured local
`download.alac_escape_repair` policy (`end_only`, `conceal`, or `none`).

## Security & Browser (`amdl-web`) Requirements

- **Network & redirect safety**: native AMDL accepts user-configured `http://` and `https://`
  endpoints (including `localhost`, LAN, Tailscale, proxy, and TUN/Fake-IP routes), rejects
  embedded URL credentials, query parameters, and fragments, honors standard environment
  proxies, and refuses HTTP redirects so Bearer tokens and challenge payloads are never
  forwarded to another host. In standalone browser (`js/wasm`) builds, network requests use
  browser `fetch()` (where the browser sandbox enforces CORS and mixed-content rules).
- **CORS for standalone browser builds**: to support browser-hosted WASM clients, the
  endpoint should answer `OPTIONS /v2/health` and `OPTIONS /v2/repair` with `204` and emit
  `Access-Control-Allow-Origin`, `Access-Control-Allow-Methods: GET, POST, OPTIONS`, and
  `Access-Control-Allow-Headers: Content-Type, Authorization` (and optionally
  `Access-Control-Expose-Headers: x-protocol-version, x-request-id`).
