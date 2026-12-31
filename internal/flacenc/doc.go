// Package flacenc implements a high-throughput, RFC 9639-compliant native FLAC
// frame encoder that operates directly on planar int32 PCM samples.
//
// Key properties:
//   - Zero planar-to-interleaved round-trip copies: callers pass planar channels
//     directly to FrameEncoder.EncodePlanar.
//   - Arbitrary caller-supplied frame numbers: parallel workers encode each frame
//     directly with its final frame number, eliminating post-encode renumbering,
//     buffer copies, and CRC recomputation.
//   - Full workspace reuse across both full 4096-sample blocks and arbitrary
//     short tail blocks (1..4095 samples).
//   - Hardware-accelerated kernels on amd64 (AVX2/FMA/BMI2/PCLMULQDQ) and arm64
//     (NEON/PMULL), with bit-exact pure-Go fallbacks selected under -tags purego
//     or on CPUs lacking optional ISA extensions.
//   - Fused PlanarMD5 for computing RFC 9639 STREAMINFO MD5 digests directly from
//     planar int32 channels without allocating full-wave interleaved PCM buffers.
package flacenc
