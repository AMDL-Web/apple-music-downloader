//go:build arm64 && !purego

#include "textflag.h"

// func kWeightStereoPlanarNEON(st *kWeightingStereoState, left, right *int32, n int) (energy, peak float64)
//
// Register allocation (all 8 coefficients + 6 state vectors stay resident in NEON):
//   V16=b0s, V17=b1s, V18=b2s, V19=na1_1, V20=na2_1, V21=na1_2, V22=na2_2, V23=neg2
//   V0=x1,   V1=x2,   V2=y1_1, V3=y1_2,   V4=y2_1,   V5=y2_2
//   V6=accE, V7=vPeak
TEXT ·kWeightStereoPlanarNEON(SB), NOSPLIT, $0-48
	MOVD st+0(FP), R0
	MOVD left+8(FP), R1
	MOVD right+16(FP), R2
	MOVD n+24(FP), R3

	VEOR V6.B16, V6.B16, V6.B16
	VEOR V7.B16, V7.B16, V7.B16
	CMP  $0, R3
	BLE  ret_zero_neon

	// Load coefficients (offsets 0..127) and state (offsets 144..239).
	MOVD   R0, R4
	VLD1.P 64(R4), [V16.D2, V17.D2, V18.D2, V19.D2]
	VLD1.P 64(R4), [V20.D2, V21.D2, V22.D2, V23.D2]
	ADD    $16, R4                                 // skip absM at offset 128
	VLD1.P 64(R4), [V0.D2, V1.D2, V2.D2, V3.D2]    // x1, x2, y1_1, y1_2
	VLD1   (R4), [V4.D2, V5.D2]                    // y2_1, y2_2

	LSR  $1, R3, R5                                // pairs = n >> 1
	CBZ  R5, check_tail_neon

loop2_neon:
	// Load 2 stereo int32 frames and convert to 2x float64 pairs.
	FMOVD.P 8(R1), F8                              // V8.S2 = [L0, L1]
	FMOVD.P 8(R2), F9                              // V9.S2 = [R0, R1]
	VZIP1   V9.S2, V8.S2, V13.S2                   // V13.S2 = [L0, R0]
	VZIP2   V9.S2, V8.S2, V14.S2                   // V14.S2 = [L1, R1]
	VSSHLL  $0, V13.S2, V13.D2
	VSSHLL  $0, V14.S2, V14.D2
	VSCVTF  V13.D2, V8.D2                          // V8  = [float64(L0), float64(R0)]
	VSCVTF  V14.D2, V9.D2                          // V9  = [float64(L1), float64(R1)]

	VFABS V8.D2, V12.D2
	VFMAX V12.D2, V7.D2, V7.D2
	VFABS V9.D2, V12.D2
	VFMAX V12.D2, V7.D2, V7.D2

	// --- Sample 0 (x[-2]=V1, x[-1]=V0, y1[-2]=V3, y1[-1]=V2, y2[-2]=V5, y2[-1]=V4) ---
	VFMUL V18.D2, V1.D2, V10.D2                    // b2s * x[-2]
	VFMLA V17.D2, V0.D2, V10.D2                    // + b1s * x[-1]
	VFMLA V16.D2, V8.D2, V10.D2                    // + b0s * x[0]
	VFMLA V20.D2, V3.D2, V10.D2                    // + na2_1 * y1[-2]
	VFMLA V19.D2, V2.D2, V10.D2                    // + na1_1 * y1[-1] -> V10 = y1[0]

	VFADD V3.D2, V10.D2, V11.D2                    // y1[0] + y1[-2]
	VFMLA V23.D2, V2.D2, V11.D2                    // + (-2) * y1[-1]
	VFMLA V22.D2, V5.D2, V11.D2                    // + na2_2 * y2[-2]
	VFMLA V21.D2, V4.D2, V11.D2                    // + na1_2 * y2[-1] -> V11 = y2[0]

	VFMLA V11.D2, V11.D2, V6.D2                    // accE += y2[0]^2

	VMOV V8.B16, V1.B16                            // V1 = x[0]
	VMOV V10.B16, V3.B16                           // V3 = y1[0]
	VMOV V11.B16, V5.B16                           // V5 = y2[0]

	// --- Sample 1 (x[-2]=V0, x[-1]=V1, y1[-2]=V2, y1[-1]=V3, y2[-2]=V4, y2[-1]=V5) ---
	VFMUL V18.D2, V0.D2, V10.D2                    // b2s * x[-1]
	VFMLA V17.D2, V1.D2, V10.D2                    // + b1s * x[0]
	VFMLA V16.D2, V9.D2, V10.D2                    // + b0s * x[1]
	VFMLA V20.D2, V2.D2, V10.D2                    // + na2_1 * y1[-1]
	VFMLA V19.D2, V3.D2, V10.D2                    // + na1_1 * y1[0] -> V10 = y1[1]

	VFADD V2.D2, V10.D2, V11.D2                    // y1[1] + y1[-1]
	VFMLA V23.D2, V3.D2, V11.D2                    // + (-2) * y1[0]
	VFMLA V22.D2, V4.D2, V11.D2                    // + na2_2 * y2[-1]
	VFMLA V21.D2, V5.D2, V11.D2                    // + na1_2 * y2[0] -> V11 = y2[1]

	VFMLA V11.D2, V11.D2, V6.D2                    // accE += y2[1]^2

	VMOV V9.B16, V0.B16                            // V0 = x[1]
	VMOV V10.B16, V2.B16                           // V2 = y1[1]
	VMOV V11.B16, V4.B16                           // V4 = y2[1]

	SUBS $1, R5
	BNE  loop2_neon

check_tail_neon:
	TBZ $0, R3, store_neon

	FMOVS  (R1), F8                                // V8.S[0] = L0
	FMOVS  (R2), F9                                // V9.S[0] = R0
	VZIP1  V9.S2, V8.S2, V13.S2                    // V13.S2 = [L0, R0]
	VSSHLL $0, V13.S2, V13.D2
	VSCVTF V13.D2, V8.D2

	VFABS V8.D2, V12.D2
	VFMAX V12.D2, V7.D2, V7.D2

	VFMUL V18.D2, V1.D2, V10.D2
	VFMLA V17.D2, V0.D2, V10.D2
	VFMLA V16.D2, V8.D2, V10.D2
	VFMLA V20.D2, V3.D2, V10.D2
	VFMLA V19.D2, V2.D2, V10.D2

	VFADD V3.D2, V10.D2, V11.D2
	VFMLA V23.D2, V2.D2, V11.D2
	VFMLA V22.D2, V5.D2, V11.D2
	VFMLA V21.D2, V4.D2, V11.D2

	VFMLA V11.D2, V11.D2, V6.D2

	VMOV V0.B16, V1.B16
	VMOV V8.B16, V0.B16
	VMOV V2.B16, V3.B16
	VMOV V10.B16, V2.B16
	VMOV V4.B16, V5.B16
	VMOV V11.B16, V4.B16

store_neon:
	ADD    $144, R0, R4
	VST1.P [V0.D2, V1.D2, V2.D2, V3.D2], 64(R4)
	VST1   [V4.D2, V5.D2], (R4)

	VFADDP V6.D2, V6.D2, V6.D2                     // V6.D[0] = sumL + sumR
	VFMAXP V7.D2, V7.D2, V7.D2                     // V7.D[0] = max(peakL, peakR)

ret_zero_neon:
	FMOVD F6, energy+32(FP)
	FMOVD F7, peak+40(FP)
	RET
