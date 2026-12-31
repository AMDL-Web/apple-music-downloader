//go:build amd64 && !purego

#include "textflag.h"

DATA lpcPermIdx<>+0(SB)/4, $0
DATA lpcPermIdx<>+4(SB)/4, $2
DATA lpcPermIdx<>+8(SB)/4, $4
DATA lpcPermIdx<>+12(SB)/4, $6
DATA lpcPermIdx<>+16(SB)/4, $0
DATA lpcPermIdx<>+20(SB)/4, $0
DATA lpcPermIdx<>+24(SB)/4, $0
DATA lpcPermIdx<>+28(SB)/4, $0
GLOBL lpcPermIdx<>(SB), RODATA|NOPTR, $32

DATA pack24Shuf<>+0(SB)/8, $0x0908060504020100
DATA pack24Shuf<>+8(SB)/8, $0xffffffff0e0d0c0a
GLOBL pack24Shuf<>(SB), RODATA|NOPTR, $16

DATA maskLow16<>+0(SB)/8, $0x0000ffff0000ffff
DATA maskLow16<>+8(SB)/8, $0x0000ffff0000ffff
DATA maskLow16<>+16(SB)/8, $0x0000ffff0000ffff
DATA maskLow16<>+24(SB)/8, $0x0000ffff0000ffff
GLOBL maskLow16<>(SB), RODATA|NOPTR, $32

// func stereoDecorrelateAndScanAVX2Asm(mid, side, l, r *int32, n int) (orL, orR, orM, orS, dL, dR, dM, dS int32)
// Precondition: n >= 8 && n % 8 == 0.
TEXT ·stereoDecorrelateAndScanAVX2Asm(SB), NOSPLIT, $0-72
	MOVQ mid+0(FP), DI
	MOVQ side+8(FP), DX
	MOVQ l+16(FP), SI
	MOVQ r+24(FP), BX
	MOVQ n+32(FP), CX

	// Broadcast l[0], r[0], m[0], s[0] into Y8..Y11.
	MOVL 0(SI), AX
	MOVL 0(BX), R8
	MOVL AX, R9
	ADDL R8, R9
	SARL $1, R9
	MOVL AX, R10
	SUBL R8, R10

	MOVD AX, X8
	VPBROADCASTD X8, Y8
	MOVD R8, X9
	VPBROADCASTD X9, Y9
	MOVD R9, X10
	VPBROADCASTD X10, Y10
	MOVD R10, X11
	VPBROADCASTD X11, Y11

	VPXOR Y4, Y4, Y4   // orL
	VPXOR Y5, Y5, Y5   // orR
	VPXOR Y6, Y6, Y6   // orM
	VPXOR Y7, Y7, Y7   // orS
	VPXOR Y12, Y12, Y12 // dL
	VPXOR Y13, Y13, Y13 // dR
	VPXOR Y14, Y14, Y14 // dM
	VPXOR Y15, Y15, Y15 // dS

loop:
	VMOVDQU 0(SI), Y0
	VMOVDQU 0(BX), Y1
	VPADDD Y1, Y0, Y2
	VPSRAD $1, Y2, Y2
	VPSUBD Y1, Y0, Y3
	VMOVDQU Y2, 0(DI)
	VMOVDQU Y3, 0(DX)

	VPOR Y0, Y4, Y4
	VPOR Y1, Y5, Y5
	VPOR Y2, Y6, Y6
	VPOR Y3, Y7, Y7

	VPXOR Y8, Y0, Y0
	VPXOR Y9, Y1, Y1
	VPXOR Y10, Y2, Y2
	VPXOR Y11, Y3, Y3
	VPOR Y0, Y12, Y12
	VPOR Y1, Y13, Y13
	VPOR Y2, Y14, Y14
	VPOR Y3, Y15, Y15

	ADDQ $32, SI
	ADDQ $32, BX
	ADDQ $32, DI
	ADDQ $32, DX
	SUBQ $8, CX
	JG loop

	// Horizontal OR reduction helper macro inline for Y4..Y7, Y12..Y15.
#define HORIZ_OR(YREG, XREG, OUT) \
	VEXTRACTI128 $1, YREG, X0; \
	VPOR X0, XREG, X0; \
	VPSHUFD $0x4E, X0, X1; \
	VPOR X1, X0, X0; \
	VPSHUFD $0xB1, X0, X1; \
	VPOR X1, X0, X0; \
	VMOVD X0, OUT

	HORIZ_OR(Y4, X4, orL+40(FP))
	HORIZ_OR(Y5, X5, orR+44(FP))
	HORIZ_OR(Y6, X6, orM+48(FP))
	HORIZ_OR(Y7, X7, orS+52(FP))
	HORIZ_OR(Y12, X12, dL+56(FP))
	HORIZ_OR(Y13, X13, dR+60(FP))
	HORIZ_OR(Y14, X14, dM+64(FP))
	HORIZ_OR(Y15, X15, dS+68(FP))
#undef HORIZ_OR

	VZEROUPPER
	RET

// func fixedAbsSumsAVX2Asm(s *int32, n int, sums *[5]uint64)
// Precondition: s points to &samples[4], n >= 8 && n % 8 == 0.
TEXT ·fixedAbsSumsAVX2Asm(SB), NOSPLIT, $0-24
	MOVQ s+0(FP), SI
	MOVQ n+8(FP), CX
	MOVQ sums+16(FP), DI

	VPXOR Y10, Y10, Y10 // sum0
	VPXOR Y11, Y11, Y11 // sum1
	VPXOR Y12, Y12, Y12 // sum2
	VPXOR Y13, Y13, Y13 // sum3
	VPXOR Y14, Y14, Y14 // sum4
	VPXOR Y15, Y15, Y15 // zero

loop:
	VMOVDQU 0(SI), Y0    // s[i]
	VMOVDQU -4(SI), Y1   // s[i-1]
	VMOVDQU -8(SI), Y2   // s[i-2]
	VMOVDQU -12(SI), Y3  // s[i-3]
	VMOVDQU -16(SI), Y4  // s[i-4]

	// Order 0: abs(s[i])
	VPABSD Y0, Y5
	VPUNPCKLDQ Y15, Y5, Y6
	VPUNPCKHDQ Y15, Y5, Y7
	VPADDQ Y6, Y10, Y10
	VPADDQ Y7, Y10, Y10

	// First differences: d1_0 = Y0-Y1, d1_1 = Y1-Y2, d1_2 = Y2-Y3, d1_3 = Y3-Y4
	VPSUBD Y1, Y0, Y0    // d1_0
	VPSUBD Y2, Y1, Y1    // d1_1
	VPSUBD Y3, Y2, Y2    // d1_2
	VPSUBD Y4, Y3, Y3    // d1_3

	// Order 1
	VPABSD Y0, Y5
	VPUNPCKLDQ Y15, Y5, Y6
	VPUNPCKHDQ Y15, Y5, Y7
	VPADDQ Y6, Y11, Y11
	VPADDQ Y7, Y11, Y11

	// Second differences
	VPSUBD Y1, Y0, Y0    // d2_0
	VPSUBD Y2, Y1, Y1    // d2_1
	VPSUBD Y3, Y2, Y2    // d2_2

	// Order 2
	VPABSD Y0, Y5
	VPUNPCKLDQ Y15, Y5, Y6
	VPUNPCKHDQ Y15, Y5, Y7
	VPADDQ Y6, Y12, Y12
	VPADDQ Y7, Y12, Y12

	// Third differences
	VPSUBD Y1, Y0, Y0    // d3_0
	VPSUBD Y2, Y1, Y1    // d3_1

	// Order 3
	VPABSD Y0, Y5
	VPUNPCKLDQ Y15, Y5, Y6
	VPUNPCKHDQ Y15, Y5, Y7
	VPADDQ Y6, Y13, Y13
	VPADDQ Y7, Y13, Y13

	// Fourth difference
	VPSUBD Y1, Y0, Y0    // d4_0
	VPABSD Y0, Y5
	VPUNPCKLDQ Y15, Y5, Y6
	VPUNPCKHDQ Y15, Y5, Y7
	VPADDQ Y6, Y14, Y14
	VPADDQ Y7, Y14, Y14

	ADDQ $32, SI
	SUBQ $8, CX
	JG loop

#define HADD_Q_TO_MEM(YREG, XREG, OFF) \
	VEXTRACTI128 $1, YREG, X0; \
	VPADDQ X0, XREG, X0; \
	VPSHUFD $0x4E, X0, X1; \
	VPADDQ X1, X0, X0; \
	VMOVQ X0, AX; \
	ADDQ AX, OFF(DI)

	HADD_Q_TO_MEM(Y10, X10, 0)
	HADD_Q_TO_MEM(Y11, X11, 8)
	HADD_Q_TO_MEM(Y12, X12, 16)
	HADD_Q_TO_MEM(Y13, X13, 24)
	HADD_Q_TO_MEM(Y14, X14, 32)
#undef HADD_Q_TO_MEM

	VZEROUPPER
	RET

// func applyWindowI32ToF64AVX2Asm(dst *float64, src *int32, win *float64, n int)
// Precondition: n >= 8 && n % 8 == 0.
TEXT ·applyWindowI32ToF64AVX2Asm(SB), NOSPLIT, $0-32
	MOVQ dst+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ win+16(FP), DX
	MOVQ n+24(FP), CX

loop:
	VCVTDQ2PD 0(SI), Y0
	VCVTDQ2PD 16(SI), Y1
	VMULPD 0(DX), Y0, Y0
	VMULPD 32(DX), Y1, Y1
	VMOVUPD Y0, 0(DI)
	VMOVUPD Y1, 32(DI)
	ADDQ $32, SI
	ADDQ $64, DX
	ADDQ $64, DI
	SUBQ $8, CX
	JG loop

	VZEROUPPER
	RET

// Helper macro to horizontally sum 4 float64 lanes in YREG and add to autoc[IDX].
#define HSUM_F64_ADD(YREG, XREG, IDX) \
	VEXTRACTF128 $1, YREG, X14; \
	VADDPD X14, XREG, X14; \
	VPERMILPD $1, X14, X15; \
	VADDSD X15, X14, X14; \
	VADDSD (IDX*8)(DI), X14, X14; \
	VMOVSD X14, (IDX*8)(DI)

// func autocorrF64FMA8Asm(autoc *float64, x *float64, n int)
// Computes lags 0..8 in a single pass over x (x points to &windowed[8], n % 4 == 0).
TEXT ·autocorrF64FMA8Asm(SB), NOSPLIT, $0-24
	MOVQ autoc+0(FP), DI
	MOVQ x+8(FP), SI
	MOVQ n+16(FP), CX

	VXORPD Y0, Y0, Y0
	VXORPD Y1, Y1, Y1
	VXORPD Y2, Y2, Y2
	VXORPD Y3, Y3, Y3
	VXORPD Y4, Y4, Y4
	VXORPD Y5, Y5, Y5
	VXORPD Y6, Y6, Y6
	VXORPD Y7, Y7, Y7
	VXORPD Y8, Y8, Y8

	TESTQ CX, CX
	JLE done
loop:
	VMOVUPD 0(SI), Y9
	VFMADD231PD 0(SI), Y9, Y0
	VFMADD231PD -8(SI), Y9, Y1
	VFMADD231PD -16(SI), Y9, Y2
	VFMADD231PD -24(SI), Y9, Y3
	VFMADD231PD -32(SI), Y9, Y4
	VFMADD231PD -40(SI), Y9, Y5
	VFMADD231PD -48(SI), Y9, Y6
	VFMADD231PD -56(SI), Y9, Y7
	VFMADD231PD -64(SI), Y9, Y8
	ADDQ $32, SI
	SUBQ $4, CX
	JG loop

done:
	HSUM_F64_ADD(Y0, X0, 0)
	HSUM_F64_ADD(Y1, X1, 1)
	HSUM_F64_ADD(Y2, X2, 2)
	HSUM_F64_ADD(Y3, X3, 3)
	HSUM_F64_ADD(Y4, X4, 4)
	HSUM_F64_ADD(Y5, X5, 5)
	HSUM_F64_ADD(Y6, X6, 6)
	HSUM_F64_ADD(Y7, X7, 7)
	HSUM_F64_ADD(Y8, X8, 8)
	VZEROUPPER
	RET

// func autocorrF64FMA12Asm(autoc *float64, x *float64, n int)
// Computes lags 0..12 in a single pass over x (x points to &windowed[12], n % 4 == 0).
TEXT ·autocorrF64FMA12Asm(SB), NOSPLIT, $0-24
	MOVQ autoc+0(FP), DI
	MOVQ x+8(FP), SI
	MOVQ n+16(FP), CX

	VXORPD Y0, Y0, Y0
	VXORPD Y1, Y1, Y1
	VXORPD Y2, Y2, Y2
	VXORPD Y3, Y3, Y3
	VXORPD Y4, Y4, Y4
	VXORPD Y5, Y5, Y5
	VXORPD Y6, Y6, Y6
	VXORPD Y7, Y7, Y7
	VXORPD Y8, Y8, Y8
	VXORPD Y9, Y9, Y9
	VXORPD Y10, Y10, Y10
	VXORPD Y11, Y11, Y11
	VXORPD Y12, Y12, Y12

	TESTQ CX, CX
	JLE done
loop:
	VMOVUPD 0(SI), Y13
	VFMADD231PD 0(SI), Y13, Y0
	VFMADD231PD -8(SI), Y13, Y1
	VFMADD231PD -16(SI), Y13, Y2
	VFMADD231PD -24(SI), Y13, Y3
	VFMADD231PD -32(SI), Y13, Y4
	VFMADD231PD -40(SI), Y13, Y5
	VFMADD231PD -48(SI), Y13, Y6
	VFMADD231PD -56(SI), Y13, Y7
	VFMADD231PD -64(SI), Y13, Y8
	VFMADD231PD -72(SI), Y13, Y9
	VFMADD231PD -80(SI), Y13, Y10
	VFMADD231PD -88(SI), Y13, Y11
	VFMADD231PD -96(SI), Y13, Y12
	ADDQ $32, SI
	SUBQ $4, CX
	JG loop

done:
	HSUM_F64_ADD(Y0, X0, 0)
	HSUM_F64_ADD(Y1, X1, 1)
	HSUM_F64_ADD(Y2, X2, 2)
	HSUM_F64_ADD(Y3, X3, 3)
	HSUM_F64_ADD(Y4, X4, 4)
	HSUM_F64_ADD(Y5, X5, 5)
	HSUM_F64_ADD(Y6, X6, 6)
	HSUM_F64_ADD(Y7, X7, 7)
	HSUM_F64_ADD(Y8, X8, 8)
	HSUM_F64_ADD(Y9, X9, 9)
	HSUM_F64_ADD(Y10, X10, 10)
	HSUM_F64_ADD(Y11, X11, 11)
	HSUM_F64_ADD(Y12, X12, 12)
	VZEROUPPER
	RET

// func autocorrF64FMA4StepAsm(autoc *float64, x *float64, n int, lag int)
// Computes 4 lags (lag..lag+3) starting at x = &windowed[lag+3], n % 4 == 0.
TEXT ·autocorrF64FMA4StepAsm(SB), NOSPLIT, $0-32
	MOVQ autoc+0(FP), DI
	MOVQ x+8(FP), SI
	MOVQ n+16(FP), CX
	MOVQ lag+24(FP), AX
	SHLQ $3, AX
	MOVQ SI, DX
	SUBQ AX, DX // DX = &windowed[3] = SI - lag*8

	VXORPD Y0, Y0, Y0
	VXORPD Y1, Y1, Y1
	VXORPD Y2, Y2, Y2
	VXORPD Y3, Y3, Y3

	TESTQ CX, CX
	JLE done
loop:
	VMOVUPD 0(SI), Y4
	VFMADD231PD 0(DX), Y4, Y0
	VFMADD231PD -8(DX), Y4, Y1
	VFMADD231PD -16(DX), Y4, Y2
	VFMADD231PD -24(DX), Y4, Y3
	ADDQ $32, SI
	ADDQ $32, DX
	SUBQ $4, CX
	JG loop

done:
	HSUM_F64_ADD(Y0, X0, 0)
	HSUM_F64_ADD(Y1, X1, 1)
	HSUM_F64_ADD(Y2, X2, 2)
	HSUM_F64_ADD(Y3, X3, 3)
	VZEROUPPER
	RET
#undef HSUM_F64_ADD

// func lpcResidualEncodeAVX2Asm(dst, src, coeffs *int32, outLen, order int, shift uint64)
// Precondition: outLen >= 8 && outLen % 8 == 0, order >= 1.
// Uses exact 64-bit VPMULDQ+VPADDQ accumulation and exact signed right shift.
TEXT ·lpcResidualEncodeAVX2Asm(SB), NOSPLIT, $0-48
	MOVQ dst+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ coeffs+16(FP), BX
	MOVQ outLen+24(FP), CX
	MOVQ order+32(FP), DX
	MOVQ shift+40(FP), AX

	// Prepare exact arithmetic right shift constants:
	//   Y12 = 0x8000000000000000 (sign mask)
	//   X13 = shift
	//   Y14 = 0x8000000000000000 >> shift (bias)
	//   Y15 = permute indices [0, 2, 4, 6, 0, 0, 0, 0]
	MOVQ $0x8000000000000000, R8
	VMOVQ R8, X12
	VPBROADCASTQ X12, Y12
	VMOVQ AX, X13
	VPSRLQ X13, Y12, Y14
	VMOVDQU lpcPermIdx<>(SB), Y15

	// R11 = &src[order] (current sample pointer, advances by 32 bytes per 8 samples)
	LEAQ (SI)(DX*4), R11

outer:
	VPXOR Y0, Y0, Y0 // acc for samples i..i+3 (4 x int64)
	VPXOR Y1, Y1, Y1 // acc for samples i+4..i+7 (4 x int64)
	LEAQ -4(R11), R8 // R8 = &src[i+order-1]
	XORQ R10, R10    // j = 0

inner:
	VPBROADCASTD (BX)(R10*4), Y2
	VPMOVSXDQ 0(R8), Y3
	VPMOVSXDQ 16(R8), Y4
	VPMULDQ Y2, Y3, Y3
	VPMULDQ Y2, Y4, Y4
	VPADDQ Y3, Y0, Y0
	VPADDQ Y4, Y1, Y1
	SUBQ $4, R8
	INCQ R10
	CMPQ R10, DX
	JL inner

	// Arithmetic right shift 64-bit signed accumulators by shift:
	//   ((acc ^ signMask) >> shift) - (signMask >> shift)
	VPXOR Y12, Y0, Y0
	VPXOR Y12, Y1, Y1
	VPSRLQ X13, Y0, Y0
	VPSRLQ X13, Y1, Y1
	VPSUBQ Y14, Y0, Y0
	VPSUBQ Y14, Y1, Y1

	// Pack low 32 bits of each int64 lane into 8 int32 predictions.
	VPERMD Y0, Y15, Y0
	VPERMD Y1, Y15, Y1
	VINSERTI128 $1, X1, Y0, Y0

	VMOVDQU 0(R11), Y2
	VPSUBD Y0, Y2, Y2
	VMOVDQU Y2, 0(DI)

	ADDQ $32, R11
	ADDQ $32, DI
	SUBQ $8, CX
	JG outer

	VZEROUPPER
	RET

// func riceFinestStatsAVX2Asm(res *int32, n int) (zzSum, maxU uint64)
// Precondition: n >= 8 && n % 8 == 0.
TEXT ·riceFinestStatsAVX2Asm(SB), NOSPLIT, $0-32
	MOVQ res+0(FP), SI
	MOVQ n+8(FP), CX

	VPXOR Y2, Y2, Y2 // sum lo
	VPXOR Y3, Y3, Y3 // sum hi
	VPXOR Y4, Y4, Y4 // maxU
	VPXOR Y5, Y5, Y5 // zero

loop:
	VMOVDQU 0(SI), Y0
	VPSRAD $31, Y0, Y1
	VPADDD Y0, Y0, Y0
	VPXOR Y1, Y0, Y0
	VPMAXUD Y0, Y4, Y4
	VPUNPCKLDQ Y5, Y0, Y1
	VPADDQ Y1, Y2, Y2
	VPUNPCKHDQ Y5, Y0, Y1
	VPADDQ Y1, Y3, Y3
	ADDQ $32, SI
	SUBQ $8, CX
	JG loop

	// Reduce sum
	VPADDQ Y3, Y2, Y2
	VEXTRACTI128 $1, Y2, X0
	VPADDQ X0, X2, X0
	VPSHUFD $0x4E, X0, X1
	VPADDQ X1, X0, X0
	VMOVQ X0, zzSum+16(FP)

	// Reduce unsigned max
	VEXTRACTI128 $1, Y4, X0
	VPMAXUD X0, X4, X0
	VPSHUFD $0x4E, X0, X1
	VPMAXUD X1, X0, X0
	VPSHUFD $0xB1, X0, X1
	VPMAXUD X1, X0, X0
	VMOVD X0, AX
	MOVLQZX AX, AX
	MOVQ AX, maxU+24(FP)

	VZEROUPPER
	RET

// func riceExactShifts4AVX2Asm(res *int32, n int, kLo uint64) (s0, s1, s2, s3 uint64)
// Precondition: n >= 8 && n % 8 == 0.
TEXT ·riceExactShifts4AVX2Asm(SB), NOSPLIT, $0-56
	MOVQ res+0(FP), SI
	MOVQ n+8(FP), CX
	VMOVQ kLo+16(FP), X10

	VPXOR Y4, Y4, Y4 // sum0
	VPXOR Y5, Y5, Y5 // sum1
	VPXOR Y6, Y6, Y6 // sum2
	VPXOR Y7, Y7, Y7 // sum3
	VPXOR Y8, Y8, Y8 // zero

loop:
	VMOVDQU 0(SI), Y0
	VPSRAD $31, Y0, Y1
	VPADDD Y0, Y0, Y0
	VPXOR Y1, Y0, Y0
	VPSRLD X10, Y0, Y0 // u >> kLo

	VPUNPCKLDQ Y8, Y0, Y2
	VPUNPCKHDQ Y8, Y0, Y3
	VPADDQ Y2, Y4, Y4
	VPADDQ Y3, Y4, Y4

	VPSRLD $1, Y0, Y0
	VPUNPCKLDQ Y8, Y0, Y2
	VPUNPCKHDQ Y8, Y0, Y3
	VPADDQ Y2, Y5, Y5
	VPADDQ Y3, Y5, Y5

	VPSRLD $1, Y0, Y0
	VPUNPCKLDQ Y8, Y0, Y2
	VPUNPCKHDQ Y8, Y0, Y3
	VPADDQ Y2, Y6, Y6
	VPADDQ Y3, Y6, Y6

	VPSRLD $1, Y0, Y0
	VPUNPCKLDQ Y8, Y0, Y2
	VPUNPCKHDQ Y8, Y0, Y3
	VPADDQ Y2, Y7, Y7
	VPADDQ Y3, Y7, Y7

	ADDQ $32, SI
	SUBQ $8, CX
	JG loop

#define HADD_Q_RET(YREG, XREG, RET_OFF) \
	VEXTRACTI128 $1, YREG, X0; \
	VPADDQ X0, XREG, X0; \
	VPSHUFD $0x4E, X0, X1; \
	VPADDQ X1, X0, X0; \
	VMOVQ X0, RET_OFF

	HADD_Q_RET(Y4, X4, s0+24(FP))
	HADD_Q_RET(Y5, X5, s1+32(FP))
	HADD_Q_RET(Y6, X6, s2+40(FP))
	HADD_Q_RET(Y7, X7, s3+48(FP))
#undef HADD_Q_RET

	VZEROUPPER
	RET

// func writeRicePartitionBMI2Asm(dst *byte, res *int32, n int, k, acc, nbit uint64) (written int, outAcc, outNbit uint64)
// Encodes n residuals with Rice parameter k (0..30) using BMI2 SHLXQ/SHRXQ + BSWAPQ.
// Caller guarantees dst has sufficient capacity (zero bounds checks inside loop).
TEXT ·writeRicePartitionBMI2Asm(SB), NOSPLIT, $0-72
	MOVQ dst+0(FP), DI       // dst cursor
	MOVQ DI, R15             // saved dst start
	MOVQ res+8(FP), SI       // res cursor
	MOVQ n+16(FP), CX        // remaining count
	MOVQ k+24(FP), R10       // k (0..30)
	MOVQ acc+32(FP), R8      // 64-bit bit accumulator (left-aligned)
	MOVQ $64, R9
	SUBQ nbit+40(FP), R9     // R9 = free = 64 - nbit (1..64)

	// R12 = stop = 1 << k; R11 = mask = stop - 1; R13 = maxQ = 56 - k
	MOVQ $1, R12
	SHLXQ R10, R12, R12
	LEAQ -1(R12), R11
	MOVQ $56, R13
	SUBQ R10, R13

	TESTQ CX, CX
	JLE done

loop:
	// Load int32 residual and zigzag to unsigned 32-bit in AX (zero-extended to 64-bit).
	MOVL 0(SI), AX
	MOVL AX, DX
	ADDL AX, AX
	SARL $31, DX
	XORL DX, AX              // EAX = uint32(zigzag), RAX zero-extended

	SHRXQ R10, AX, BX        // BX = q = u >> k
	ANDQ R11, AX             // AX = rem = u & mask
	ORQ R12, AX              // AX = val = stop | rem

	CMPQ BX, R13
	JA slow_outlier

	// Fast path: nb = q + k + 1 (1..57)
	LEAQ 1(BX)(R10*1), DX    // DX = nb
	CMPQ DX, R9
	JB fits
	JE exact

	// Split across 64-bit word boundary: rem = nb - free (1..56)
	SUBQ R9, DX              // DX = rem
	SHRXQ DX, AX, BX         // top bits of val
	ORQ BX, R8
	BSWAPQ R8
	MOVQ R8, 0(DI)
	ADDQ $8, DI
	MOVQ $64, R9
	SUBQ DX, R9              // free = 64 - rem
	SHLXQ R9, AX, R8         // acc = val << free
	ADDQ $4, SI
	DECQ CX
	JNZ loop
	JMP done

fits:
	SUBQ DX, R9              // free -= nb
	SHLXQ R9, AX, BX
	ORQ BX, R8
	ADDQ $4, SI
	DECQ CX
	JNZ loop
	JMP done

exact:
	ORQ AX, R8
	BSWAPQ R8
	MOVQ R8, 0(DI)
	ADDQ $8, DI
	XORQ R8, R8
	MOVQ $64, R9
	ADDQ $4, SI
	DECQ CX
	JNZ loop
	JMP done

slow_outlier:
	// Emit q zero bits by advancing free / flushing words.
zero_loop:
	CMPQ BX, R9
	JB zeros_done
	BSWAPQ R8
	MOVQ R8, 0(DI)
	ADDQ $8, DI
	SUBQ R9, BX
	XORQ R8, R8
	MOVQ $64, R9
	JMP zero_loop

zeros_done:
	SUBQ BX, R9              // free -= q (1..64)
	LEAQ 1(R10), DX          // nb = k + 1 (1..31)
	CMPQ DX, R9
	JB fits
	JE exact

	SUBQ R9, DX
	SHRXQ DX, AX, BX
	ORQ BX, R8
	BSWAPQ R8
	MOVQ R8, 0(DI)
	ADDQ $8, DI
	MOVQ $64, R9
	SUBQ DX, R9
	SHLXQ R9, AX, R8
	ADDQ $4, SI
	DECQ CX
	JNZ loop

done:
	SUBQ R15, DI
	MOVQ DI, written+48(FP)
	MOVQ R8, outAcc+56(FP)
	MOVQ $64, AX
	SUBQ R9, AX
	MOVQ AX, outNbit+64(FP)
	RET

// func packStereo16LEAVX2Asm(dst *byte, l, r *int32, n int)
// Precondition: n >= 8 && n % 8 == 0.
TEXT ·packStereo16LEAVX2Asm(SB), NOSPLIT, $0-32
	MOVQ dst+0(FP), DI
	MOVQ l+8(FP), SI
	MOVQ r+16(FP), DX
	MOVQ n+24(FP), CX
	VMOVDQU maskLow16<>(SB), Y2

loop:
	VMOVDQU 0(SI), Y0
	VMOVDQU 0(DX), Y1
	VPAND Y2, Y0, Y0
	VPSLLD $16, Y1, Y1
	VPOR Y1, Y0, Y0
	VMOVDQU Y0, 0(DI)
	ADDQ $32, SI
	ADDQ $32, DX
	ADDQ $32, DI
	SUBQ $8, CX
	JG loop

	VZEROUPPER
	RET

// func packStereo24LESSSE3Asm(dst *byte, l, r *int32, n int)
// Precondition: n >= 4 && n % 4 == 0, and dst has at least n*6 + 4 bytes available.
TEXT ·packStereo24LESSSE3Asm(SB), NOSPLIT, $0-32
	MOVQ dst+0(FP), DI
	MOVQ l+8(FP), SI
	MOVQ r+16(FP), DX
	MOVQ n+24(FP), CX
	MOVOU pack24Shuf<>(SB), X4

loop:
	MOVOU 0(SI), X0
	MOVOU 0(DX), X1
	MOVO X0, X2
	PUNPCKLLQ X1, X0  // L0, R0, L1, R1
	PUNPCKHLQ X1, X2  // L2, R2, L3, R3
	PSHUFB X4, X0     // 12 bytes + 4 zeros
	PSHUFB X4, X2     // 12 bytes + 4 zeros
	MOVOU X0, 0(DI)
	MOVOU X2, 12(DI)
	ADDQ $16, SI
	ADDQ $16, DX
	ADDQ $24, DI
	SUBQ $4, CX
	JG loop
	RET
