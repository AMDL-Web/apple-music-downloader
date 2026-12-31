//go:build arm64 && !purego

#include "textflag.h"

// Helper macro: horizontally sum 2 float64 lanes in VREG/FREG and add to autoc[IDX].
#define NEON_HSUM_F64_ADD(VREG, FREG, IDX) \
	VEXT $8, VREG.B16, VREG.B16, V16.B16; \
	FADDD F16, FREG, F16; \
	FMOVD (IDX*8)(R0), F17; \
	FADDD F16, F17, F17; \
	FMOVD F17, (IDX*8)(R0)

// func autocorrF64NEON8Asm(autoc *float64, x *float64, n int)
// Computes lags 0..8 in a single pass using NEON FMLA (float64x2).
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
	SUB $64, R1, R3 // R3 = x - 8*8 (for lags 8..0)
loop:
	VLD1 (R1), [V16.D2]
	VFMLA V16.D2, V16.D2, V0.D2
	SUB $8, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V1.D2
	SUB $16, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V2.D2
	SUB $24, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V3.D2
	SUB $32, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V4.D2
	SUB $40, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V5.D2
	SUB $48, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V6.D2
	SUB $56, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V7.D2
	VLD1 (R3), [V17.D2]
	VFMLA V17.D2, V16.D2, V8.D2

	ADD $16, R1, R1
	ADD $16, R3, R3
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
// Computes lags 0..12 in a single pass using NEON FMLA (float64x2).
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
loop:
	VLD1 (R1), [V16.D2]
	VFMLA V16.D2, V16.D2, V0.D2
	SUB $8, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V1.D2
	SUB $16, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V2.D2
	SUB $24, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V3.D2
	SUB $32, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V4.D2
	SUB $40, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V5.D2
	SUB $48, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V6.D2
	SUB $56, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V7.D2
	SUB $64, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V8.D2
	SUB $72, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V9.D2
	SUB $80, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V10.D2
	SUB $88, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V11.D2
	SUB $96, R1, R4
	VLD1 (R4), [V17.D2]
	VFMLA V17.D2, V16.D2, V12.D2

	ADD $16, R1, R1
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
#undef NEON_HSUM_F64_ADD

// func lpcResidualEncodeArm64Asm(dst, src, coeffs *int32, outLen, order int, shift uint64)
// Exact 64-bit SMADDL accumulation for all orders 1..32.
TEXT ·lpcResidualEncodeArm64Asm(SB), NOSPLIT, $0-48
	MOVD dst+0(FP), R0
	MOVD src+8(FP), R1
	MOVD coeffs+16(FP), R2
	MOVD outLen+24(FP), R3
	MOVD order+32(FP), R4
	MOVD shift+40(FP), R5

	// R6 = &src[order]
	ADD R4<<2, R1, R6

outer:
	MOVD $0, R7          // acc = 0 (int64)
	SUB $4, R6, R8       // R8 = &src[i+order-1]
	MOVD R2, R9          // R9 = &coeffs[0]
	MOVD R4, R10         // j = order

inner:
	MOVW.P 4(R9), R11    // coeff[j]
	MOVW.P -4(R8), R12   // src[base-j]
	SMADDL R11, R12, R7, R7
	SUB $1, R10, R10
	CBNZ R10, inner

	ASR R5, R7, R7
	MOVW.P 4(R6), R11    // src[i+order]
	SUBW R7, R11, R11
	MOVW.P R11, 4(R0)
	SUB $1, R3, R3
	CBNZ R3, outer
	RET

// func fixedAbsSumsArm64Asm(s *int32, n int, sums *[5]uint64)
// Precondition: s points to &samples[4], n >= 1.
TEXT ·fixedAbsSumsArm64Asm(SB), NOSPLIT, $0-24
	MOVD s+0(FP), R0
	MOVD n+8(FP), R1
	MOVD sums+16(FP), R2

	MOVD 0(R2), R10
	MOVD 8(R2), R11
	MOVD 16(R2), R12
	MOVD 24(R2), R13
	MOVD 32(R2), R14

loop:
	MOVW (R0), R3
	MOVW -4(R0), R4
	MOVW -8(R0), R5
	MOVW -12(R0), R6
	MOVW -16(R0), R7

	// Order 0
	CMPW $0, R3
	CNEGW LT, R3, R8
	ADD R8.UXTW, R10, R10

	// First diffs
	SUBW R4, R3, R3      // d1_0
	SUBW R5, R4, R4      // d1_1
	SUBW R6, R5, R5      // d1_2
	SUBW R7, R6, R6      // d1_3
	CMPW $0, R3
	CNEGW LT, R3, R8
	ADD R8.UXTW, R11, R11

	// Second diffs
	SUBW R4, R3, R3      // d2_0
	SUBW R5, R4, R4      // d2_1
	SUBW R6, R5, R5      // d2_2
	CMPW $0, R3
	CNEGW LT, R3, R8
	ADD R8.UXTW, R12, R12

	// Third diffs
	SUBW R4, R3, R3      // d3_0
	SUBW R5, R4, R4      // d3_1
	CMPW $0, R3
	CNEGW LT, R3, R8
	ADD R8.UXTW, R13, R13

	// Fourth diff
	SUBW R4, R3, R3      // d4_0
	CMPW $0, R3
	CNEGW LT, R3, R8
	ADD R8.UXTW, R14, R14

	ADD $4, R0, R0
	SUB $1, R1, R1
	CBNZ R1, loop

	MOVD R10, 0(R2)
	MOVD R11, 8(R2)
	MOVD R12, 16(R2)
	MOVD R13, 24(R2)
	MOVD R14, 32(R2)
	RET

// func riceFinestStatsArm64Asm(res *int32, n int) (zzSum, maxU uint64)
TEXT ·riceFinestStatsArm64Asm(SB), NOSPLIT, $0-32
	MOVD res+0(FP), R0
	MOVD n+8(FP), R1
	MOVD $0, R2 // zzSum
	MOVD $0, R3 // maxU

	CBZ R1, done
loop:
	MOVW.P 4(R0), R4
	ASRW $31, R4, R5
	LSLW $1, R4, R4
	EORW R5, R4, R4       // R4 = uint32(zigzag), zero-extended to 64-bit
	ADD R4, R2, R2
	CMP R3, R4
	CSEL HI, R4, R3, R3
	SUB $1, R1, R1
	CBNZ R1, loop

done:
	MOVD R2, zzSum+16(FP)
	MOVD R3, maxU+24(FP)
	RET

// func riceExactShifts4Arm64Asm(res *int32, n int, kLo uint64) (s0, s1, s2, s3 uint64)
TEXT ·riceExactShifts4Arm64Asm(SB), NOSPLIT, $0-56
	MOVD res+0(FP), R0
	MOVD n+8(FP), R1
	MOVD kLo+16(FP), R2
	MOVD $0, R3 // s0
	MOVD $0, R4 // s1
	MOVD $0, R5 // s2
	MOVD $0, R6 // s3

	CBZ R1, done
loop:
	MOVW.P 4(R0), R7
	ASRW $31, R7, R8
	LSLW $1, R7, R7
	EORW R8, R7, R7       // u (zero-extended 32-bit)
	LSR R2, R7, R7        // u >> kLo
	ADD R7, R3, R3
	ADD R7>>1, R4, R4
	ADD R7>>2, R5, R5
	ADD R7>>3, R6, R6
	SUB $1, R1, R1
	CBNZ R1, loop

done:
	MOVD R3, s0+24(FP)
	MOVD R4, s1+32(FP)
	MOVD R5, s2+40(FP)
	MOVD R6, s3+48(FP)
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

// func packStereo16LEArm64Asm(dst *byte, l, r *int32, n int)
// Precondition: n >= 2 && n % 2 == 0.
TEXT ·packStereo16LEArm64Asm(SB), NOSPLIT, $0-32
	MOVD dst+0(FP), R0
	MOVD l+8(FP), R1
	MOVD r+16(FP), R2
	MOVD n+24(FP), R3

loop:
	MOVW.P 4(R1), R4
	MOVW.P 4(R2), R5
	AND $0xffff, R4, R4
	ORR R5<<16, R4, R4
	MOVW.P R4, 4(R0)

	MOVW.P 4(R1), R6
	MOVW.P 4(R2), R7
	AND $0xffff, R6, R6
	ORR R7<<16, R6, R6
	MOVW.P R6, 4(R0)

	SUB $2, R3, R3
	CBNZ R3, loop
	RET

