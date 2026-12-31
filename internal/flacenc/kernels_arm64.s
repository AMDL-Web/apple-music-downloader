//go:build arm64 && !purego

#include "textflag.h"

DATA pack24TblArm64<>+0(SB)/8, $0x0908060504020100
DATA pack24TblArm64<>+8(SB)/8, $0xffffffff0e0d0c0a
GLOBL pack24TblArm64<>(SB), RODATA|NOPTR, $16

// func stereoDecorrelateAndScanNEONAsm(mid, side, l, r *int32, n int) (orL, orR, orM, orS, dL, dR, dM, dS int32)
// Precondition: n >= 4 && n % 4 == 0.
TEXT ·stereoDecorrelateAndScanNEONAsm(SB), NOSPLIT, $0-72
	MOVD mid+0(FP), R0
	MOVD side+8(FP), R1
	MOVD l+16(FP), R2
	MOVD r+24(FP), R3
	MOVD n+32(FP), R4

	// Broadcast l[0], r[0], m[0], s[0] into V8..V11.
	MOVW (R2), R5
	MOVW (R3), R6
	ADDW R6, R5, R7
	ASRW $1, R7, R7
	SUBW R6, R5, R8

	VDUP R5, V8.S4
	VDUP R6, V9.S4
	VDUP R7, V10.S4
	VDUP R8, V11.S4

	VEOR V4.B16, V4.B16, V4.B16   // orL
	VEOR V5.B16, V5.B16, V5.B16   // orR
	VEOR V6.B16, V6.B16, V6.B16   // orM
	VEOR V7.B16, V7.B16, V7.B16   // orS
	VEOR V12.B16, V12.B16, V12.B16 // dL
	VEOR V13.B16, V13.B16, V13.B16 // dR
	VEOR V14.B16, V14.B16, V14.B16 // dM
	VEOR V15.B16, V15.B16, V15.B16 // dS

loop:
	VLD1.P 16(R2), [V0.S4]
	VLD1.P 16(R3), [V1.S4]
	VSHADD V1.S4, V0.S4, V2.S4    // mid = (l + r) >> 1 (exact floor halving add)
	VSUB V1.S4, V0.S4, V3.S4      // side = l - r
	VST1.P [V2.S4], 16(R0)
	VST1.P [V3.S4], 16(R1)

	VORR V0.B16, V4.B16, V4.B16
	VORR V1.B16, V5.B16, V5.B16
	VORR V2.B16, V6.B16, V6.B16
	VORR V3.B16, V7.B16, V7.B16

	VEOR V8.B16, V0.B16, V0.B16
	VEOR V9.B16, V1.B16, V1.B16
	VEOR V10.B16, V2.B16, V2.B16
	VEOR V11.B16, V3.B16, V3.B16
	VORR V0.B16, V12.B16, V12.B16
	VORR V1.B16, V13.B16, V13.B16
	VORR V2.B16, V14.B16, V14.B16
	VORR V3.B16, V15.B16, V15.B16

	SUB $4, R4, R4
	CBNZ R4, loop

#define NEON_HORIZ_OR32(VREG, OUT) \
	VMOV VREG.D[0], R5; \
	VMOV VREG.D[1], R6; \
	ORR R6, R5, R5; \
	ORR R5>>32, R5, R5; \
	MOVW R5, OUT

	NEON_HORIZ_OR32(V4, orL+40(FP))
	NEON_HORIZ_OR32(V5, orR+44(FP))
	NEON_HORIZ_OR32(V6, orM+48(FP))
	NEON_HORIZ_OR32(V7, orS+52(FP))
	NEON_HORIZ_OR32(V12, dL+56(FP))
	NEON_HORIZ_OR32(V13, dR+60(FP))
	NEON_HORIZ_OR32(V14, dM+64(FP))
	NEON_HORIZ_OR32(V15, dS+68(FP))
#undef NEON_HORIZ_OR32
	RET

// func fixedAbsSumsNEONAsm(s *int32, n int, sums *[5]uint64)
// Precondition: s points to &samples[4], n >= 4 && n % 4 == 0.
TEXT ·fixedAbsSumsNEONAsm(SB), NOSPLIT, $0-24
	MOVD s+0(FP), R0
	MOVD n+8(FP), R1
	MOVD sums+16(FP), R2

	VEOR V10.B16, V10.B16, V10.B16 // sum0 (2 x uint64)
	VEOR V11.B16, V11.B16, V11.B16 // sum1
	VEOR V12.B16, V12.B16, V12.B16 // sum2
	VEOR V13.B16, V13.B16, V13.B16 // sum3
	VEOR V14.B16, V14.B16, V14.B16 // sum4

	SUB $4, R0, R3
	SUB $8, R0, R4
	SUB $12, R0, R5
	SUB $16, R0, R6

loop:
	VLD1.P 16(R0), [V0.S4] // s[i..i+3]
	VLD1.P 16(R3), [V1.S4] // s[i-1..i+2]
	VLD1.P 16(R4), [V2.S4] // s[i-2..i+1]
	VLD1.P 16(R5), [V3.S4] // s[i-3..i]
	VLD1.P 16(R6), [V4.S4] // s[i-4..i-1]

	// Order 0
	VABS V0.S4, V5.S4
	VUADDW V5.S2, V10.D2, V10.D2
	VUADDW2 V5.S4, V10.D2, V10.D2

	// First differences
	VSUB V1.S4, V0.S4, V0.S4 // d1_0
	VSUB V2.S4, V1.S4, V1.S4 // d1_1
	VSUB V3.S4, V2.S4, V2.S4 // d1_2
	VSUB V4.S4, V3.S4, V3.S4 // d1_3

	VABS V0.S4, V5.S4
	VUADDW V5.S2, V11.D2, V11.D2
	VUADDW2 V5.S4, V11.D2, V11.D2

	// Second differences
	VSUB V1.S4, V0.S4, V0.S4 // d2_0
	VSUB V2.S4, V1.S4, V1.S4 // d2_1
	VSUB V3.S4, V2.S4, V2.S4 // d2_2

	VABS V0.S4, V5.S4
	VUADDW V5.S2, V12.D2, V12.D2
	VUADDW2 V5.S4, V12.D2, V12.D2

	// Third differences
	VSUB V1.S4, V0.S4, V0.S4 // d3_0
	VSUB V2.S4, V1.S4, V1.S4 // d3_1

	VABS V0.S4, V5.S4
	VUADDW V5.S2, V13.D2, V13.D2
	VUADDW2 V5.S4, V13.D2, V13.D2

	// Fourth difference
	VSUB V1.S4, V0.S4, V0.S4 // d4_0
	VABS V0.S4, V5.S4
	VUADDW V5.S2, V14.D2, V14.D2
	VUADDW2 V5.S4, V14.D2, V14.D2

	SUB $4, R1, R1
	CBNZ R1, loop

#define NEON_HADD_U64_MEM(VREG, OFF) \
	VMOV VREG.D[0], R7; \
	VMOV VREG.D[1], R8; \
	ADD R8, R7, R7; \
	MOVD OFF(R2), R9; \
	ADD R7, R9, R9; \
	MOVD R9, OFF(R2)

	NEON_HADD_U64_MEM(V10, 0)
	NEON_HADD_U64_MEM(V11, 8)
	NEON_HADD_U64_MEM(V12, 16)
	NEON_HADD_U64_MEM(V13, 24)
	NEON_HADD_U64_MEM(V14, 32)
#undef NEON_HADD_U64_MEM
	RET

// func applyWindowI32ToF64NEONAsm(dst *float64, src *int32, win *float64, n int)
// Precondition: n >= 4 && n % 4 == 0.
TEXT ·applyWindowI32ToF64NEONAsm(SB), NOSPLIT, $0-32
	MOVD dst+0(FP), R0
	MOVD src+8(FP), R1
	MOVD win+16(FP), R2
	MOVD n+24(FP), R3

loop:
	VLD1.P 16(R1), [V0.S4]
	VSSHLL $0, V0.S2, V1.D2
	VSSHLL2 $0, V0.S4, V2.D2
	VSCVTF V1.D2, V1.D2
	VSCVTF V2.D2, V2.D2
	VLD1.P 16(R2), [V3.D2]
	VLD1.P 16(R2), [V4.D2]
	VFMUL V3.D2, V1.D2, V1.D2
	VFMUL V4.D2, V2.D2, V2.D2
	VST1.P [V1.D2], 16(R0)
	VST1.P [V2.D2], 16(R0)
	SUB $4, R3, R3
	CBNZ R3, loop
	RET

// Helper macro: horizontally sum 2 float64 lanes in VREG/FREG and add to autoc[IDX].
#define NEON_HSUM_F64_ADD(VREG, FREG, IDX) \
	VEXT $8, VREG.B16, VREG.B16, V16.B16; \
	FADDD F16, FREG, F16; \
	FMOVD (IDX*8)(R0), F17; \
	FADDD F16, F17, F17; \
	FMOVD F17, (IDX*8)(R0)

// func autocorrF64NEON8Asm(autoc *float64, x *float64, n int)
// Computes lags 0..8 in a single pass using 1 memory load per 2 samples + NEON VEXT + VFMLA.
// Precondition: x points to &windowed[8], n % 2 == 0.
TEXT ·autocorrF64NEON8Asm(SB), NOSPLIT, $0-24
	MOVD autoc+0(FP), R0
	MOVD x+8(FP), R1
	MOVD n+16(FP), R2

	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V2.B16, V2.B16, V2.B16
	VEOR V3.B16, V3.B16, V3.B16
	VEOR V4.B16, V4.B16, V4.B16
	VEOR V5.B16, V5.B16, V5.B16
	VEOR V6.B16, V6.B16, V6.B16
	VEOR V7.B16, V7.B16, V7.B16
	VEOR V8.B16, V8.B16, V8.B16

	CBZ R2, done

	// Prime sliding history registers from x[-8..-1]:
	//   V21 = [x[-8], x[-7]], V20 = [x[-6], x[-5]], V19 = [x[-4], x[-3]], V18 = [x[-2], x[-1]]
	SUB $64, R1, R3
	VLD1.P 16(R3), [V21.D2]
	VLD1.P 16(R3), [V20.D2]
	VLD1.P 16(R3), [V19.D2]
	VLD1.P 16(R3), [V18.D2]

loop:
	VLD1.P 16(R1), [V16.D2]             // [x[i], x[i+1]]
	VEXT $8, V16.B16, V18.B16, V22.B16  // lag 1: [x[i-1], x[i]]
	VEXT $8, V18.B16, V19.B16, V23.B16  // lag 3: [x[i-3], x[i-2]]
	VEXT $8, V19.B16, V20.B16, V24.B16  // lag 5: [x[i-5], x[i-4]]
	VEXT $8, V20.B16, V21.B16, V25.B16  // lag 7: [x[i-7], x[i-6]]

	VFMLA V16.D2, V16.D2, V0.D2
	VFMLA V22.D2, V16.D2, V1.D2
	VFMLA V18.D2, V16.D2, V2.D2
	VFMLA V23.D2, V16.D2, V3.D2
	VFMLA V19.D2, V16.D2, V4.D2
	VFMLA V24.D2, V16.D2, V5.D2
	VFMLA V20.D2, V16.D2, V6.D2
	VFMLA V25.D2, V16.D2, V7.D2
	VFMLA V21.D2, V16.D2, V8.D2

	VMOV V20.B16, V21.B16
	VMOV V19.B16, V20.B16
	VMOV V18.B16, V19.B16
	VMOV V16.B16, V18.B16

	SUB $2, R2, R2
	CBNZ R2, loop

done:
	NEON_HSUM_F64_ADD(V0, F0, 0)
	NEON_HSUM_F64_ADD(V1, F1, 1)
	NEON_HSUM_F64_ADD(V2, F2, 2)
	NEON_HSUM_F64_ADD(V3, F3, 3)
	NEON_HSUM_F64_ADD(V4, F4, 4)
	NEON_HSUM_F64_ADD(V5, F5, 5)
	NEON_HSUM_F64_ADD(V6, F6, 6)
	NEON_HSUM_F64_ADD(V7, F7, 7)
	NEON_HSUM_F64_ADD(V8, F8, 8)
	RET

// func autocorrF64NEON12Asm(autoc *float64, x *float64, n int)
// Computes lags 0..12 in a single pass using 1 memory load per 2 samples + NEON VEXT + VFMLA.
TEXT ·autocorrF64NEON12Asm(SB), NOSPLIT, $0-24
	MOVD autoc+0(FP), R0
	MOVD x+8(FP), R1
	MOVD n+16(FP), R2

	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V2.B16, V2.B16, V2.B16
	VEOR V3.B16, V3.B16, V3.B16
	VEOR V4.B16, V4.B16, V4.B16
	VEOR V5.B16, V5.B16, V5.B16
	VEOR V6.B16, V6.B16, V6.B16
	VEOR V7.B16, V7.B16, V7.B16
	VEOR V8.B16, V8.B16, V8.B16
	VEOR V9.B16, V9.B16, V9.B16
	VEOR V10.B16, V10.B16, V10.B16
	VEOR V11.B16, V11.B16, V11.B16
	VEOR V12.B16, V12.B16, V12.B16

	CBZ R2, done

	// Prime sliding history registers from x[-12..-1]: V23..V18
	SUB $96, R1, R3
	VLD1.P 16(R3), [V23.D2]
	VLD1.P 16(R3), [V22.D2]
	VLD1.P 16(R3), [V21.D2]
	VLD1.P 16(R3), [V20.D2]
	VLD1.P 16(R3), [V19.D2]
	VLD1.P 16(R3), [V18.D2]

loop:
	VLD1.P 16(R1), [V16.D2]
	VEXT $8, V16.B16, V18.B16, V24.B16  // lag 1
	VEXT $8, V18.B16, V19.B16, V25.B16  // lag 3
	VEXT $8, V19.B16, V20.B16, V26.B16  // lag 5
	VEXT $8, V20.B16, V21.B16, V27.B16  // lag 7
	VEXT $8, V21.B16, V22.B16, V28.B16  // lag 9
	VEXT $8, V22.B16, V23.B16, V29.B16  // lag 11

	VFMLA V16.D2, V16.D2, V0.D2
	VFMLA V24.D2, V16.D2, V1.D2
	VFMLA V18.D2, V16.D2, V2.D2
	VFMLA V25.D2, V16.D2, V3.D2
	VFMLA V19.D2, V16.D2, V4.D2
	VFMLA V26.D2, V16.D2, V5.D2
	VFMLA V20.D2, V16.D2, V6.D2
	VFMLA V27.D2, V16.D2, V7.D2
	VFMLA V21.D2, V16.D2, V8.D2
	VFMLA V28.D2, V16.D2, V9.D2
	VFMLA V22.D2, V16.D2, V10.D2
	VFMLA V29.D2, V16.D2, V11.D2
	VFMLA V23.D2, V16.D2, V12.D2

	VMOV V22.B16, V23.B16
	VMOV V21.B16, V22.B16
	VMOV V20.B16, V21.B16
	VMOV V19.B16, V20.B16
	VMOV V18.B16, V19.B16
	VMOV V16.B16, V18.B16

	SUB $2, R2, R2
	CBNZ R2, loop

done:
	NEON_HSUM_F64_ADD(V0, F0, 0)
	NEON_HSUM_F64_ADD(V1, F1, 1)
	NEON_HSUM_F64_ADD(V2, F2, 2)
	NEON_HSUM_F64_ADD(V3, F3, 3)
	NEON_HSUM_F64_ADD(V4, F4, 4)
	NEON_HSUM_F64_ADD(V5, F5, 5)
	NEON_HSUM_F64_ADD(V6, F6, 6)
	NEON_HSUM_F64_ADD(V7, F7, 7)
	NEON_HSUM_F64_ADD(V8, F8, 8)
	NEON_HSUM_F64_ADD(V9, F9, 9)
	NEON_HSUM_F64_ADD(V10, F10, 10)
	NEON_HSUM_F64_ADD(V11, F11, 11)
	NEON_HSUM_F64_ADD(V12, F12, 12)
	RET

// func autocorrF64NEON4StepAsm(autoc *float64, x *float64, n int, lag int)
// Computes 4 lags (lag..lag+3) starting at x = &windowed[lag+3], n % 2 == 0.
TEXT ·autocorrF64NEON4StepAsm(SB), NOSPLIT, $0-32
	MOVD autoc+0(FP), R0
	MOVD x+8(FP), R1
	MOVD n+16(FP), R2
	MOVD lag+24(FP), R3
	SUB R3<<3, R1, R5 // R5 = &windowed[3] = x - lag*8

	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V2.B16, V2.B16, V2.B16
	VEOR V3.B16, V3.B16, V3.B16

	CBZ R2, done
loop:
	VLD1 (R1), [V16.D2]
	VLD1 (R5), [V17.D2]
	VFMLA V17.D2, V16.D2, V0.D2
	SUB $8, R5, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V1.D2
	SUB $16, R5, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V2.D2
	SUB $24, R5, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V3.D2

	ADD $16, R1, R1
	ADD $16, R5, R5
	SUB $2, R2, R2
	CBNZ R2, loop

done:
	NEON_HSUM_F64_ADD(V0, F0, 0)
	NEON_HSUM_F64_ADD(V1, F1, 1)
	NEON_HSUM_F64_ADD(V2, F2, 2)
	NEON_HSUM_F64_ADD(V3, F3, 3)
	RET
#undef NEON_HSUM_F64_ADD

// func lpcResidualEncodeNEONAsm(dst, src, coeffs *int32, outLen, order int, shift uint64)
// Precondition: outLen >= 8 && outLen % 8 == 0, order >= 1.
// 8-sample unrolled exact 64-bit NEON VSMLAL / VSMLAL2 + VSSHL (-shift) + VXTN/VXTN2.
TEXT ·lpcResidualEncodeNEONAsm(SB), NOSPLIT, $0-48
	MOVD dst+0(FP), R0
	MOVD src+8(FP), R1
	MOVD coeffs+16(FP), R2
	MOVD outLen+24(FP), R3
	MOVD order+32(FP), R4
	MOVD shift+40(FP), R5

	// Broadcast -shift into V7.D2 for exact 64-bit arithmetic right shift via VSSHL.
	NEG R5, R5
	VDUP R5, V7.D2

	// R6 = &src[order]
	ADD R4<<2, R1, R6

outer:
	VEOR V0.B16, V0.B16, V0.B16 // acc lanes 0..1 (int64x2)
	VEOR V1.B16, V1.B16, V1.B16 // acc lanes 2..3 (int64x2)
	VEOR V4.B16, V4.B16, V4.B16 // acc lanes 4..5 (int64x2)
	VEOR V5.B16, V5.B16, V5.B16 // acc lanes 6..7 (int64x2)
	SUB $4, R6, R8              // R8 = &src[i+order-1]
	ADD $12, R6, R12            // R12 = &src[i+order+3] (= R8 + 16)
	MOVD R2, R9                 // R9 = &coeffs[0]
	MOVD R4, R10                // j = order

inner:
	MOVW.P 4(R9), R11           // coeff[j]
	VDUP R11, V2.S4
	VLD1 (R8), [V3.S4]          // src[i+order-1-j .. +3]
	VLD1 (R12), [V6.S4]         // src[i+order+3-j .. +7]
	VSMLAL V2.S2, V3.S2, V0.D2
	VSMLAL2 V2.S4, V3.S4, V1.D2
	VSMLAL V2.S2, V6.S2, V4.D2
	VSMLAL2 V2.S4, V6.S4, V5.D2
	SUB $4, R8, R8
	SUB $4, R12, R12
	SUB $1, R10, R10
	CBNZ R10, inner

	// Exact arithmetic right shift by shift (via VSSHL with -shift).
	VSSHL V7.D2, V0.D2, V0.D2
	VSSHL V7.D2, V1.D2, V1.D2
	VSSHL V7.D2, V4.D2, V4.D2
	VSSHL V7.D2, V5.D2, V5.D2

	// Narrow 8 x int64 -> 8 x int32 predictions in V0.S4 and V4.S4.
	VXTN V0.D2, V0.S2
	VXTN2 V1.D2, V0.S4
	VXTN V4.D2, V4.S2
	VXTN2 V5.D2, V4.S4

	VLD1.P 16(R6), [V3.S4]      // src[i+order .. +3]
	VLD1.P 16(R6), [V6.S4]      // src[i+order+4 .. +7]
	VSUB V0.S4, V3.S4, V3.S4
	VSUB V4.S4, V6.S4, V6.S4
	VST1.P [V3.S4], 16(R0)
	VST1.P [V6.S4], 16(R0)

	SUB $8, R3, R3
	CBNZ R3, outer
	RET

// func riceFinestStatsNEONAsm(res *int32, n int) (zzSum, maxU uint64)
// Precondition: n >= 4 && n % 4 == 0.
TEXT ·riceFinestStatsNEONAsm(SB), NOSPLIT, $0-32
	MOVD res+0(FP), R0
	MOVD n+8(FP), R1

	VEOR V2.B16, V2.B16, V2.B16 // zzSum (2 x uint64)
	VEOR V3.B16, V3.B16, V3.B16 // maxU  (4 x uint32)

loop:
	VLD1.P 16(R0), [V0.S4]
	VSSHR $31, V0.S4, V1.S4     // r >> 31 (sign mask)
	VSHL $1, V0.S4, V0.S4       // r << 1
	VEOR V1.B16, V0.B16, V0.B16 // u = zigzag(r)
	VUMAX V0.S4, V3.S4, V3.S4
	VUADDW V0.S2, V2.D2, V2.D2
	VUADDW2 V0.S4, V2.D2, V2.D2
	SUB $4, R1, R1
	CBNZ R1, loop

	// Reduce zzSum
	VMOV V2.D[0], R2
	VMOV V2.D[1], R3
	ADD R3, R2, R2
	MOVD R2, zzSum+16(FP)

	// Reduce maxU across 4 uint32 lanes
	VUMAXV V3.S4, V3
	VMOV V3.S[0], R4
	MOVWU R4, R4
	MOVD R4, maxU+24(FP)
	RET

// func riceExactShifts4NEONAsm(res *int32, n int, kLo uint64) (s0, s1, s2, s3 uint64)
// Precondition: n >= 4 && n % 4 == 0.
TEXT ·riceExactShifts4NEONAsm(SB), NOSPLIT, $0-56
	MOVD res+0(FP), R0
	MOVD n+8(FP), R1
	MOVD kLo+16(FP), R2

	// Broadcast -kLo into V8.S4 for unsigned right shift via VUSHL.
	NEGW R2, R2
	VDUP R2, V8.S4

	VEOR V4.B16, V4.B16, V4.B16 // s0 (2 x uint64)
	VEOR V5.B16, V5.B16, V5.B16 // s1
	VEOR V6.B16, V6.B16, V6.B16 // s2
	VEOR V7.B16, V7.B16, V7.B16 // s3

loop:
	VLD1.P 16(R0), [V0.S4]
	VSSHR $31, V0.S4, V1.S4
	VSHL $1, V0.S4, V0.S4
	VEOR V1.B16, V0.B16, V0.B16 // u = zigzag(r)
	VUSHL V8.S4, V0.S4, V0.S4   // u >> kLo

	VUADDW V0.S2, V4.D2, V4.D2
	VUADDW2 V0.S4, V4.D2, V4.D2

	VUSHR $1, V0.S4, V0.S4
	VUADDW V0.S2, V5.D2, V5.D2
	VUADDW2 V0.S4, V5.D2, V5.D2

	VUSHR $1, V0.S4, V0.S4
	VUADDW V0.S2, V6.D2, V6.D2
	VUADDW2 V0.S4, V6.D2, V6.D2

	VUSHR $1, V0.S4, V0.S4
	VUADDW V0.S2, V7.D2, V7.D2
	VUADDW2 V0.S4, V7.D2, V7.D2

	SUB $4, R1, R1
	CBNZ R1, loop

#define NEON_HADD_U64_RET(VREG, RET_OFF) \
	VMOV VREG.D[0], R3; \
	VMOV VREG.D[1], R4; \
	ADD R4, R3, R3; \
	MOVD R3, RET_OFF

	NEON_HADD_U64_RET(V4, s0+24(FP))
	NEON_HADD_U64_RET(V5, s1+32(FP))
	NEON_HADD_U64_RET(V6, s2+40(FP))
	NEON_HADD_U64_RET(V7, s3+48(FP))
#undef NEON_HADD_U64_RET
	RET

// func writeRicePartitionArm64Asm(dst *byte, res *int32, n int, k, acc, nbit uint64) (written int, outAcc, outNbit uint64)
TEXT ·writeRicePartitionArm64Asm(SB), NOSPLIT, $0-72
	MOVD dst+0(FP), R0       // dst cursor
	MOVD R0, R15             // saved dst start
	MOVD res+8(FP), R1       // res cursor
	MOVD n+16(FP), R2        // remaining count
	MOVD k+24(FP), R3        // k (0..30)
	MOVD acc+32(FP), R4      // 64-bit bit accumulator (left-aligned)
	MOVD $64, R5
	MOVD nbit+40(FP), R6
	SUB R6, R5, R5           // R5 = free = 64 - nbit (1..64)

	MOVD $1, R6
	LSL R3, R6, R6           // R6 = stop = 1 << k
	SUB $1, R6, R7           // R7 = mask = stop - 1
	MOVD $56, R8
	SUB R3, R8, R8           // R8 = maxQ = 56 - k

	CBZ R2, done

loop:
	MOVW.P 4(R1), R9
	ASRW $31, R9, R10
	LSLW $1, R9, R9
	EORW R10, R9, R9         // R9 = u (uint32 zero-extended)

	LSR R3, R9, R10          // R10 = q = u >> k
	AND R7, R9, R9           // R9 = u & mask
	ORR R6, R9, R9           // R9 = val = stop | rem

	CMP R8, R10
	BHI slow_outlier

	// nb = q + k + 1
	ADD R3, R10, R11
	ADD $1, R11, R11
	CMP R5, R11
	BLO fits
	BEQ exact

	// Split across 64-bit word boundary: rem = nb - free (1..56)
	SUB R5, R11, R11         // R11 = rem
	LSR R11, R9, R12
	ORR R12, R4, R4
	REV R4, R4
	MOVD.P R4, 8(R0)
	MOVD $64, R5
	SUB R11, R5, R5          // free = 64 - rem
	LSL R5, R9, R4           // acc = val << free
	SUB $1, R2, R2
	CBNZ R2, loop
	B done

fits:
	SUB R11, R5, R5          // free -= nb
	LSL R5, R9, R12
	ORR R12, R4, R4
	SUB $1, R2, R2
	CBNZ R2, loop
	B done

exact:
	ORR R9, R4, R4
	REV R4, R4
	MOVD.P R4, 8(R0)
	MOVD $0, R4
	MOVD $64, R5
	SUB $1, R2, R2
	CBNZ R2, loop
	B done

slow_outlier:
zero_loop:
	CMP R5, R10
	BLO zeros_done
	REV R4, R4
	MOVD.P R4, 8(R0)
	SUB R5, R10, R10
	MOVD $0, R4
	MOVD $64, R5
	B zero_loop

zeros_done:
	SUB R10, R5, R5          // free -= q
	ADD $1, R3, R11          // nb = k + 1
	CMP R5, R11
	BLO fits
	BEQ exact

	SUB R5, R11, R11
	LSR R11, R9, R12
	ORR R12, R4, R4
	REV R4, R4
	MOVD.P R4, 8(R0)
	MOVD $64, R5
	SUB R11, R5, R5
	LSL R5, R9, R4
	SUB $1, R2, R2
	CBNZ R2, loop

done:
	SUB R15, R0, R0
	MOVD R0, written+48(FP)
	MOVD R4, outAcc+56(FP)
	MOVD $64, R1
	SUB R5, R1, R1
	MOVD R1, outNbit+64(FP)
	RET

// func packStereo16LENEONAsm(dst *byte, l, r *int32, n int)
// Precondition: n >= 4 && n % 4 == 0.
TEXT ·packStereo16LENEONAsm(SB), NOSPLIT, $0-32
	MOVD dst+0(FP), R0
	MOVD l+8(FP), R1
	MOVD r+16(FP), R2
	MOVD n+24(FP), R3

	MOVW $0xffff, R4
	VDUP R4, V2.S4

loop:
	VLD1.P 16(R1), [V0.S4]
	VLD1.P 16(R2), [V1.S4]
	VAND V2.B16, V0.B16, V0.B16
	VSHL $16, V1.S4, V1.S4
	VORR V1.B16, V0.B16, V0.B16
	VST1.P [V0.S4], 16(R0)
	SUB $4, R3, R3
	CBNZ R3, loop
	RET

// func packStereo24LENEONAsm(dst *byte, l, r *int32, n int)
// Precondition: n >= 4 && n % 4 == 0, and dst has at least n*6 + 4 bytes available.
TEXT ·packStereo24LENEONAsm(SB), NOSPLIT, $0-32
	MOVD dst+0(FP), R0
	MOVD l+8(FP), R1
	MOVD r+16(FP), R2
	MOVD n+24(FP), R3

	MOVD $pack24TblArm64<>(SB), R4
	VLD1 (R4), [V4.B16]

loop:
	VLD1.P 16(R1), [V0.S4]
	VLD1.P 16(R2), [V1.S4]
	VZIP1 V1.S4, V0.S4, V2.S4    // L0, R0, L1, R1
	VZIP2 V1.S4, V0.S4, V3.S4    // L2, R2, L3, R3
	VTBL V4.B16, [V2.B16], V2.B16
	VTBL V4.B16, [V3.B16], V3.B16
	VST1 [V2.B16], (R0)
	ADD $12, R0, R5
	VST1 [V3.B16], (R5)
	ADD $24, R0, R0
	SUB $4, R3, R3
	CBNZ R3, loop
	RET
