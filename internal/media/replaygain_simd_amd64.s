//go:build amd64 && !purego

#include "textflag.h"

// kWeightingStereoState offsets (verified by TestKWeightingStereoStateLayout):
//   0(SI):   b0s   [2]float64
//   16(SI):  b1s   [2]float64
//   32(SI):  b2s   [2]float64
//   48(SI):  na1_1 [2]float64
//   64(SI):  na2_1 [2]float64
//   80(SI):  na1_2 [2]float64
//   96(SI):  na2_2 [2]float64
//   112(SI): neg2  [2]float64
//   128(SI): absM  [2]uint64
//   144(SI): x1    [2]float64
//   160(SI): x2    [2]float64
//   176(SI): y1_1  [2]float64
//   192(SI): y1_2  [2]float64
//   208(SI): y2_1  [2]float64
//   224(SI): y2_2  [2]float64

// func kWeightStereoPlanarAVX2FMA(st *kWeightingStereoState, left, right *int32, n int) (energy, peak float64)
TEXT ·kWeightStereoPlanarAVX2FMA(SB), NOSPLIT, $0-48
	MOVQ st+0(FP), SI
	MOVQ left+8(FP), AX
	MOVQ right+16(FP), BX
	MOVQ n+24(FP), CX

	VXORPD X6, X6, X6          // accE  = [0, 0]
	VXORPD X7, X7, X7          // vPeak = [0, 0]
	CMPQ   CX, $0
	JLE    ret_zero_avx2

	VMOVUPD 160(SI), X0        // x2   = x[n-2]
	VMOVUPD 144(SI), X1        // x1   = x[n-1]
	VMOVUPD 192(SI), X2        // y1_2 = y1[n-2]
	VMOVUPD 176(SI), X3        // y1_1 = y1[n-1]
	VMOVUPD 224(SI), X4        // y2_2 = y2[n-2]
	VMOVUPD 208(SI), X5        // y2_1 = y2[n-1]
	VMOVUPD 128(SI), X8        // absM
	VMOVUPD 112(SI), X9        // neg2 = [-2.0, -2.0]

	XORQ DX, DX                // i = 0
	MOVQ CX, R8
	ANDQ $-2, R8               // limit = n &^ 1
	CMPQ DX, R8
	JGE  check_tail_avx2

loop2_avx2:
	// Load 2 stereo frames: (L0, R0) -> X10, (L1, R1) -> X11.
	VMOVQ      (AX)(DX*4), X10
	VMOVQ      (BX)(DX*4), X11
	VPUNPCKLDQ X11, X10, X15   // [L0, R0, L1, R1]
	VCVTDQ2PD  X15, X10        // [float64(L0), float64(R0)]
	VPSRLDQ    $8, X15, X15    // [L1, R1, 0, 0]
	VCVTDQ2PD  X15, X11        // [float64(L1), float64(R1)]

	VANDPD X8, X10, X14
	VMAXPD X14, X7, X7
	VANDPD X8, X11, X14
	VMAXPD X14, X7, X7

	// --- Sample 0 ---
	VMULPD      32(SI), X0, X12
	VFMADD231PD 16(SI), X1, X12
	VFMADD231PD 0(SI), X10, X12
	VFMADD231PD 64(SI), X2, X12
	VFMADD231PD 48(SI), X3, X12     // X12 = y1[0]

	VADDPD      X2, X12, X13
	VFMADD231PD X9, X3, X13
	VFMADD231PD 96(SI), X4, X13
	VFMADD231PD 80(SI), X5, X13     // X13 = y2[0]

	VFMADD231PD X13, X13, X6        // accE += y2[0]^2

	VMOVAPD X10, X0                 // X0 = x[0]
	VMOVAPD X12, X2                 // X2 = y1[0]
	VMOVAPD X13, X4                 // X4 = y2[0]

	// --- Sample 1 ---
	VMULPD      32(SI), X1, X12
	VFMADD231PD 16(SI), X0, X12
	VFMADD231PD 0(SI), X11, X12
	VFMADD231PD 64(SI), X3, X12
	VFMADD231PD 48(SI), X2, X12     // X12 = y1[1]

	VADDPD      X3, X12, X13
	VFMADD231PD X9, X2, X13
	VFMADD231PD 96(SI), X5, X13
	VFMADD231PD 80(SI), X4, X13     // X13 = y2[1]

	VFMADD231PD X13, X13, X6        // accE += y2[1]^2

	VMOVAPD X11, X1                 // X1 = x[1]
	VMOVAPD X12, X3                 // X3 = y1[1]
	VMOVAPD X13, X5                 // X5 = y2[1]

	ADDQ $2, DX
	CMPQ DX, R8
	JL   loop2_avx2

check_tail_avx2:
	CMPQ DX, CX
	JGE  store_avx2

	VMOVD      (AX)(DX*4), X10
	VMOVD      (BX)(DX*4), X11
	VPUNPCKLDQ X11, X10, X15
	VCVTDQ2PD  X15, X10

	VANDPD X8, X10, X14
	VMAXPD X14, X7, X7

	VMULPD      32(SI), X0, X12
	VFMADD231PD 16(SI), X1, X12
	VFMADD231PD 0(SI), X10, X12
	VFMADD231PD 64(SI), X2, X12
	VFMADD231PD 48(SI), X3, X12

	VADDPD      X2, X12, X13
	VFMADD231PD X9, X3, X13
	VFMADD231PD 96(SI), X4, X13
	VFMADD231PD 80(SI), X5, X13

	VFMADD231PD X13, X13, X6

	VMOVAPD X1, X0
	VMOVAPD X10, X1
	VMOVAPD X3, X2
	VMOVAPD X12, X3
	VMOVAPD X5, X4
	VMOVAPD X13, X5

store_avx2:
	VMOVUPD X0, 160(SI)
	VMOVUPD X1, 144(SI)
	VMOVUPD X2, 192(SI)
	VMOVUPD X3, 176(SI)
	VMOVUPD X4, 224(SI)
	VMOVUPD X5, 208(SI)

	VUNPCKHPD X6, X6, X12
	VADDSD    X12, X6, X6
	VUNPCKHPD X7, X7, X12
	VMAXSD    X12, X7, X7

ret_zero_avx2:
	VMOVSD X6, energy+32(FP)
	VMOVSD X7, peak+40(FP)
	RET

// func kWeightStereoPlanarSSE2(st *kWeightingStereoState, left, right *int32, n int) (energy, peak float64)
// Note: Go structs are only guaranteed 8-byte aligned, so every memory read of
// [2]float64 uses MOVUPD rather than direct SSE2 ALU memory operands.
TEXT ·kWeightStereoPlanarSSE2(SB), NOSPLIT, $0-48
	MOVQ st+0(FP), SI
	MOVQ left+8(FP), AX
	MOVQ right+16(FP), BX
	MOVQ n+24(FP), CX

	XORPD X6, X6               // accE  = [0, 0]
	XORPD X7, X7               // vPeak = [0, 0]
	CMPQ  CX, $0
	JLE   ret_zero_sse2

	MOVUPD 160(SI), X0         // x2
	MOVUPD 144(SI), X1         // x1
	MOVUPD 192(SI), X2         // y1_2
	MOVUPD 176(SI), X3         // y1_1
	MOVUPD 224(SI), X4         // y2_2
	MOVUPD 208(SI), X5         // y2_1
	MOVUPD 128(SI), X8         // absM
	MOVUPD 112(SI), X9         // neg2

	XORQ DX, DX
	MOVQ CX, R8
	ANDQ $-2, R8
	CMPQ DX, R8
	JGE  check_tail_sse2

loop2_sse2:
	MOVQ      (AX)(DX*4), X10
	MOVQ      (BX)(DX*4), X11
	PUNPCKLLQ X11, X10         // [L0, R0, L1, R1]
	MOVAPD    X10, X11
	PSRLO     $8, X11          // [L1, R1, 0, 0]
	CVTPL2PD  X10, X10         // [float64(L0), float64(R0)]
	CVTPL2PD  X11, X11         // [float64(L1), float64(R1)]

	MOVAPD X10, X14
	ANDPD  X8, X14
	MAXPD  X14, X7
	MOVAPD X11, X14
	ANDPD  X8, X14
	MAXPD  X14, X7

	// --- Sample 0 ---
	MOVUPD 32(SI), X12
	MULPD  X0, X12
	MOVUPD 16(SI), X14
	MULPD  X1, X14
	ADDPD  X14, X12
	MOVUPD 0(SI), X14
	MULPD  X10, X14
	ADDPD  X14, X12
	MOVUPD 64(SI), X14
	MULPD  X2, X14
	ADDPD  X14, X12
	MOVUPD 48(SI), X14
	MULPD  X3, X14
	ADDPD  X14, X12            // X12 = y1[0]

	MOVAPD X12, X13
	ADDPD  X2, X13
	MOVAPD X3, X14
	MULPD  X9, X14
	ADDPD  X14, X13
	MOVUPD 96(SI), X14
	MULPD  X4, X14
	ADDPD  X14, X13
	MOVUPD 80(SI), X14
	MULPD  X5, X14
	ADDPD  X14, X13            // X13 = y2[0]

	MOVAPD X13, X14
	MULPD  X14, X14
	ADDPD  X14, X6

	MOVAPD X10, X0
	MOVAPD X12, X2
	MOVAPD X13, X4

	// --- Sample 1 ---
	MOVUPD 32(SI), X12
	MULPD  X1, X12
	MOVUPD 16(SI), X14
	MULPD  X0, X14
	ADDPD  X14, X12
	MOVUPD 0(SI), X14
	MULPD  X11, X14
	ADDPD  X14, X12
	MOVUPD 64(SI), X14
	MULPD  X3, X14
	ADDPD  X14, X12
	MOVUPD 48(SI), X14
	MULPD  X2, X14
	ADDPD  X14, X12            // X12 = y1[1]

	MOVAPD X12, X13
	ADDPD  X3, X13
	MOVAPD X2, X14
	MULPD  X9, X14
	ADDPD  X14, X13
	MOVUPD 96(SI), X14
	MULPD  X5, X14
	ADDPD  X14, X13
	MOVUPD 80(SI), X14
	MULPD  X4, X14
	ADDPD  X14, X13            // X13 = y2[1]

	MOVAPD X13, X14
	MULPD  X14, X14
	ADDPD  X14, X6

	MOVAPD X11, X1
	MOVAPD X12, X3
	MOVAPD X13, X5

	ADDQ $2, DX
	CMPQ DX, R8
	JL   loop2_sse2

check_tail_sse2:
	CMPQ DX, CX
	JGE  store_sse2

	MOVL      (AX)(DX*4), R9
	MOVD      R9, X10
	MOVL      (BX)(DX*4), R9
	MOVD      R9, X11
	PUNPCKLLQ X11, X10
	CVTPL2PD  X10, X10

	MOVAPD X10, X14
	ANDPD  X8, X14
	MAXPD  X14, X7

	MOVUPD 32(SI), X12
	MULPD  X0, X12
	MOVUPD 16(SI), X14
	MULPD  X1, X14
	ADDPD  X14, X12
	MOVUPD 0(SI), X14
	MULPD  X10, X14
	ADDPD  X14, X12
	MOVUPD 64(SI), X14
	MULPD  X2, X14
	ADDPD  X14, X12
	MOVUPD 48(SI), X14
	MULPD  X3, X14
	ADDPD  X14, X12

	MOVAPD X12, X13
	ADDPD  X2, X13
	MOVAPD X3, X14
	MULPD  X9, X14
	ADDPD  X14, X13
	MOVUPD 96(SI), X14
	MULPD  X4, X14
	ADDPD  X14, X13
	MOVUPD 80(SI), X14
	MULPD  X5, X14
	ADDPD  X14, X13

	MOVAPD X13, X14
	MULPD  X14, X14
	ADDPD  X14, X6

	MOVAPD X1, X0
	MOVAPD X10, X1
	MOVAPD X3, X2
	MOVAPD X12, X3
	MOVAPD X5, X4
	MOVAPD X13, X5

store_sse2:
	MOVUPD X0, 160(SI)
	MOVUPD X1, 144(SI)
	MOVUPD X2, 192(SI)
	MOVUPD X3, 176(SI)
	MOVUPD X4, 224(SI)
	MOVUPD X5, 208(SI)

	MOVAPD   X6, X12
	UNPCKHPD X12, X12
	ADDSD    X12, X6
	MOVAPD   X7, X12
	UNPCKHPD X12, X12
	MAXSD    X12, X7

ret_zero_sse2:
	MOVSD X6, energy+32(FP)
	MOVSD X7, peak+40(FP)
	RET
