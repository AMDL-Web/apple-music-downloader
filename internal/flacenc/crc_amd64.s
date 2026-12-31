//go:build amd64 && !purego

#include "textflag.h"

// Constants for MSB-first CRC-16 (poly 0x18005, init 0) PCLMULQDQ folding.
// Each pair stores [lo64 = k(D+64), hi64 = k(D)] so:
//   PCLMULQDQ $0x01, K, X  computes X_hi64 * k(D+64)
//   PCLMULQDQ $0x10, K, X  computes X_lo64 * k(D)

DATA crc16Bswap<>+0(SB)/8, $0x08090a0b0c0d0e0f
DATA crc16Bswap<>+8(SB)/8, $0x0001020304050607
GLOBL crc16Bswap<>(SB), RODATA|NOPTR, $16

DATA crc16K512<>+0(SB)/8, $0x0000000000001446  // k(576)
DATA crc16K512<>+8(SB)/8, $0x0000000000008107  // k(512)
GLOBL crc16K512<>(SB), RODATA|NOPTR, $16

DATA crc16K384<>+0(SB)/8, $0x0000000000004aaa  // k(448)
DATA crc16K384<>+8(SB)/8, $0x000000000000926f  // k(384)
GLOBL crc16K384<>(SB), RODATA|NOPTR, $16

DATA crc16K256<>+0(SB)/8, $0x0000000000009323  // k(320)
DATA crc16K256<>+8(SB)/8, $0x0000000000008011  // k(256)
GLOBL crc16K256<>(SB), RODATA|NOPTR, $16

DATA crc16K128<>+0(SB)/8, $0x0000000000001666  // k(192)
DATA crc16K128<>+8(SB)/8, $0x0000000000000106  // k(128)
GLOBL crc16K128<>(SB), RODATA|NOPTR, $16

DATA crc16K64_80<>+0(SB)/8, $0x0000000000008113 // k(64)
DATA crc16K64_80<>+8(SB)/8, $0x0000000000008663 // k(80)
GLOBL crc16K64_80<>(SB), RODATA|NOPTR, $16

DATA crc16K48_Mu<>+0(SB)/8, $0x000000000000807b // k(48)
DATA crc16K48_Mu<>+8(SB)/8, $0x00000001fffbffe7 // mu = floor(x^48 / P(x))
GLOBL crc16K48_Mu<>(SB), RODATA|NOPTR, $16

DATA crc16Poly<>+0(SB)/8, $0x0000000000018005   // P(x) = x^16 + x^15 + x^2 + 1
DATA crc16Poly<>+8(SB)/8, $0x00000000ffffffff   // 32-bit low mask
GLOBL crc16Poly<>(SB), RODATA|NOPTR, $16

// func crc16PCLMULAsm(p *byte, n int) uint16
// Precondition: n >= 64 and n % 16 == 0.
TEXT ·crc16PCLMULAsm(SB), NOSPLIT, $0-18
	MOVQ p+0(FP), SI
	MOVQ n+8(FP), CX

	MOVOU crc16Bswap<>(SB), X7
	MOVOU crc16K512<>(SB), X6

	// Load initial 64 bytes (4 x 16-byte chunks) and byte-reverse to big-endian polynomial order.
	MOVOU 0(SI), X0
	MOVOU 16(SI), X1
	MOVOU 32(SI), X2
	MOVOU 48(SI), X3
	PSHUFB X7, X0
	PSHUFB X7, X1
	PSHUFB X7, X2
	PSHUFB X7, X3
	ADDQ $64, SI
	SUBQ $64, CX

loop64:
	CMPQ CX, $64
	JL fold4

	MOVOU 0(SI), X8
	MOVOU 16(SI), X9
	MOVOU 32(SI), X10
	MOVOU 48(SI), X11
	PSHUFB X7, X8
	PSHUFB X7, X9
	PSHUFB X7, X10
	PSHUFB X7, X11

	MOVO X0, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X0
	PXOR X4, X0
	PXOR X8, X0

	MOVO X1, X5
	PCLMULQDQ $0x01, X6, X5
	PCLMULQDQ $0x10, X6, X1
	PXOR X5, X1
	PXOR X9, X1

	MOVO X2, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X2
	PXOR X4, X2
	PXOR X10, X2

	MOVO X3, X5
	PCLMULQDQ $0x01, X6, X5
	PCLMULQDQ $0x10, X6, X3
	PXOR X5, X3
	PXOR X11, X3

	ADDQ $64, SI
	SUBQ $64, CX
	JMP loop64

fold4:
	// Fold X0 (D=384), X1 (D=256), X2 (D=128) into X3.
	MOVOU crc16K384<>(SB), X6
	MOVO X0, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X0
	PXOR X4, X3
	PXOR X0, X3

	MOVOU crc16K256<>(SB), X6
	MOVO X1, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X1
	PXOR X4, X3
	PXOR X1, X3

	MOVOU crc16K128<>(SB), X6
	MOVO X2, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X2
	PXOR X4, X3
	PXOR X2, X3

loop16:
	CMPQ CX, $16
	JL reduce
	MOVOU 0(SI), X8
	PSHUFB X7, X8
	MOVO X3, X4
	PCLMULQDQ $0x01, X6, X4
	PCLMULQDQ $0x10, X6, X3
	PXOR X4, X3
	PXOR X8, X3
	ADDQ $16, SI
	SUBQ $16, CX
	JMP loop16

reduce:
	// T1 = (X3_hi64 * k(64)) ^ X3_lo64  (degree <= 78)
	MOVOU crc16K64_80<>(SB), X6
	MOVO X3, X4
	PCLMULQDQ $0x01, X6, X4    // X3_hi64 * k(64)
	PSLLDQ $8, X3
	PSRLDQ $8, X3              // X3 = [0, X3_lo64]
	PXOR X4, X3                // X3 = T1 (bits [78:0])

	// R = (T1_hi64 * k(80)) ^ (T1_lo_hi32 * k(48)) ^ (T1_lo_lo32 << 16)
	MOVO X3, X4
	PCLMULQDQ $0x11, X6, X4    // T1_hi64 * k(80) -> fits in lo64

	MOVOU crc16K48_Mu<>(SB), X5
	MOVO X3, X1
	PSLLDQ $8, X1
	PSRLDQ $8, X1              // X1_lo64 = T1_lo64
	MOVO X1, X2
	PSRLQ $32, X2              // X2_lo64 = T1_lo_hi32
	PCLMULQDQ $0x00, X5, X2    // T1_lo_hi32 * k(48)

	MOVOU crc16Poly<>(SB), X6  // X6_lo64 = poly, X6_hi64 = 0xFFFFFFFF
	MOVO X6, X0
	PSRLDQ $8, X0              // X0_lo64 = 0xFFFFFFFF
	PAND X0, X1                // X1_lo64 = T1_lo_lo32
	PSLLQ $16, X1              // X1_lo64 = T1_lo_lo32 << 16

	PXOR X4, X1
	PXOR X2, X1                // X1_lo64 = R (48-bit)

	// Barrett reduction: Q = clmul(R >> 16, mu) >> 32; CRC = (R ^ clmul(Q, poly)) & 0xFFFF
	MOVO X1, X2
	PSRLQ $16, X2              // X2_lo64 = R >> 16
	PCLMULQDQ $0x10, X5, X2    // (R >> 16) * mu (X5_hi64)
	PSRLQ $32, X2              // X2_lo64 = Q
	PCLMULQDQ $0x00, X6, X2    // Q * poly (X6_lo64)
	PXOR X2, X1

	MOVQ X1, AX
	MOVW AX, ret+16(FP)
	RET
