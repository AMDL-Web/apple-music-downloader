# ALAC Remote Lossless Repair Protocol (v2)

> Type: reference

AMDL supports an optional, open HTTP protocol (`protocol_version: "v2"`) for restoring
Apple Music server-side ALAC escape-frame tail damage losslessly. The feature is disabled
by default, pre-fills `https://repair.amdl.dev` as the default public `https://` endpoint
(any compatible self-hosted endpoint can be configured instead), and uses a **zero-trust
challenge-response verification flow** so the client independently verifies master identity
before writing a single byte to disk.

## Why a Challenge-Response Protocol

Apple Music's server-side ALAC packager occasionally overwrites the final 4 bytes of an
uncompressed escape frame (`notCompressed = 1`), clobbering 23 bits of the last stereo PCM
sample along with the 3-bit `TYPE_END` element and 6 zero pad bits. Because ALAC carries no
frame CRC or whole-track PCM MD5, a client cannot prove locally that arbitrary replacement
samples came from the exact same lossless master.

Under the v2 protocol, the client sends only small local alignment anchors and a random
16-byte `challenge_nonce`. The server must prove possession of a bit-identical reference
master around every damaged frame by returning a salted `proof_sha256` digest over the
intact surrounding PCM samples.

## Endpoints

A compatible service implements two endpoints under its configured base URL (for example
`https://repair.example.com`):

### `GET /v2/health`

Connectivity and protocol probe invoked by **Test** in Settings
(`POST /api/v1/config/test-network` with `target: "alac_repair_remote"`).

- **Authentication**: optional `Authorization: Bearer <token>` when configured.
- **Success**: HTTP `200` with JSON:

```json
{"protocol_version": "v2", "status": "ok"}
```

- **Auth failure**: HTTP `401` / `403`.

### `POST /v2/repair`

Requests lossless replacement samples for one damaged stereo ALAC track.

#### Request Headers

- `Content-Type: application/json`
- `Authorization: Bearer <token>` (optional, sent only when `download.alac_repair_remote_token` is non-empty)

#### Request Body

```json
{
  "protocol_version": "v2",
  "isrc": "JPU902400123",
  "sample_rate": 44100,
  "bit_depth": 16,
  "channels": 2,
  "samples_per_frame": 4096,
  "total_samples": 8251430,
  "challenge_nonce": "0123456789abcdef0123456789abcdef",
  "anchor": {
    "sample_index": 240000,
    "count": 64,
    "pcm_b64": "<base64 interleaved signed int32_le>"
  },
  "frames": [
    {
      "pkt0": 996,
      "sample_index": 4083711,
      "ctx_left": 4096,
      "ctx_right": 4096,
      "ctx_excluded_rel": [],
      "orig_l": -11000,
      "orig_r": 8192
    }
  ]
}
```

- `challenge_nonce`: 32 lowercase hex characters encoding 16 random bytes generated per request.
- `anchor.pcm_b64`: Base64 of `anchor.count * channels` interleaved signed 32-bit little-endian
  integers (`int32_le`), sign-extended from the track's native `bit_depth` (16 or 24).
- `frames[]`: 0-based damaged escape packet index `pkt0`, its last sample index
  `sample_index`, the intact surrounding verification window `[sample_index - ctx_left, sample_index + ctx_right]`
  excluding `sample_index` itself and any relative offsets listed in `ctx_excluded_rel`
  (used when adjacent escape frames are also damaged).
- `orig_l` / `orig_r`: optional decoded values of the damaged sample before repair.

#### Proof Hash Formula

For each requested frame, both server and client compute `proof_sha256` as lowercase hex:

```text
proof_sha256 = SHA-256(
    raw_nonce_16B           // 16 decoded bytes of challenge_nonce
 || uint32_le(pkt0)         // 0-based ALAC packet index
 || uint32_le(ctx_left)     // samples before sample_index
 || uint32_le(ctx_right)    // samples after sample_index
 || intact_pcm_le           // interleaved int32_le of every sample in
                            // [sample_index - ctx_left, sample_index + ctx_right]
                            // skipping rel == 0 and any rel in ctx_excluded_rel
)
```

#### Response Body

Response bodies are capped at 64 KiB.

```json
{
  "protocol_version": "v2",
  "status": "matched",
  "request_id": "req_01...",
  "patches": [
    {
      "pkt0": 996,
      "l": -10959,
      "r": -19368,
      "proof_sha256": "..."
    }
  ]
}
```

- `status`: `"matched"` when every requested frame is verified and patched; otherwise a
  non-matched status such as `"not_found"`, `"master_mismatch"`, or `"bad_request"` with an
  optional diagnostic `reason` or `error` field. Unknown extra response fields are ignored.

## Client-Side Zero-Trust Verification Gates

AMDL never trusts a server response blindly. Every returned patch must pass four local
checks before modifying the file:

1. **Frame & bit-depth bounds**: every requested `pkt0` is present once, no unrequested
   packet is included, and `(l, r)` fall within the signed 16-bit or 24-bit integer range.
2. **Cryptographic `proof_sha256`**: the client independently recomputes `proof_sha256`
   using its local decoded neighborhood PCM and the per-request `challenge_nonce`, proving
   bit-identical master alignment across the entire surrounding window.
3. **Surviving high-bit mask**: Apple's tail overwrite preserves the undamaged upper bits
   of the final sample (all 24 bits of `L` plus the sign bit of `R` in 24-bit stereo; the
   top 9 bits of `L` in 16-bit stereo). Any mismatch against the surviving local bits is
   rejected immediately.
4. **Local acoustic sanity & post-patch re-decode**: a bilateral AR/VAR predictor checks
   that the restored sample has no extreme impulse outlier; after writing the patch to an
   atomic temporary file and removing any `AlacBroken` tag with zero `mdat` shift, AMDL
   re-decodes the surrounding frames and runs full pure-Go MP4/ALAC verification to confirm
   only the damaged tail sample changed and every intact neighbor is bit-identical.

If any check fails, the network times out, or the server reports a mismatch, AMDL leaves
the download intact and falls back transparently to the configured local
`download.alac_escape_repair` policy (`end_only`, `conceal`, or `none`).

## Security & Browser (`amdl-web`) Requirements

- **SSRF protection**: native AMDL enforces `https://` public hosts only, validates
  resolved IPs at dial time (blocking loopback, RFC 1918/4193 private, link-local, CGNAT,
  RFC 5737 documentation, Class E, NAT64, and multicast addresses), and refuses HTTP
  redirects. In standalone browser (`js/wasm`) builds, network requests use browser
  `fetch()` (where the browser sandbox enforces CORS and scheme rules instead of custom
  TCP dialers).
- **CORS for standalone browser builds**: to support browser-hosted WASM clients, the
  endpoint should answer `OPTIONS /v2/health` and `OPTIONS /v2/repair` with `204` and emit
  `Access-Control-Allow-Origin`, `Access-Control-Allow-Methods: GET, POST, OPTIONS`, and
  `Access-Control-Allow-Headers: Content-Type, Authorization`.
