#include "textflag.h"

// SME instructions use WORD until the Go assembler supports them.
TEXT ·vectorBytes(SB), NOSPLIT, $0-8
	WORD $0x04bf5820 // rdsvl x0, #1
	MOVD R0, ret+0(FP)
	RET

// One strip of up to 16 output rows. No calls in streaming mode.
// R0 = k, R1 = scratch, R2 = packed panels, R3/R4 = dst and row stride,
// R5 = remaining columns, R6 = valid rows.
TEXT ·outer(SB), NOSPLIT, $0-72
	MOVD k+0(FP), R0
	MOVD scratch+8(FP), R1
	MOVD b+16(FP), R2
	MOVD dst+24(FP), R3
	MOVD stride+32(FP), R4
	MOVD n+40(FP), R5
	MOVD rows+48(FP), R6
	MOVD a+56(FP), R10
	MOVD step+64(FP), R11
	LSL $2, R11
	LSL $2, R4
	WORD $0xd503477f // smstart
	WORD $0x2598e3e0 // ptrue p0.s
	MOVD R1, R7
	MOVD R0, R9

// Load rows vertically into a tile and write them back horizontally.
// Both the last source row and the last column may be partial.
transpose:
	WORD $0x25a917e1 // whilelt p1.s, xzr, x9
	WORD $0xc00800ff // zero {za}
	MOVD R10, R8
	MOVD ZR, R12
read:
	WORD $0xe09f8500 // ld1w {za0v.s[w12, 0]}, p1/z, [x8]
	ADD R11, R8
	ADD $1, R12
	CMP R6, R12
	BLT read
	MOVD ZR, R12
write:
	WORD $0xe0bf00e0 // st1w {za0h.s[w12, 0]}, p0, [x7]
	ADD $64, R7
	SUBS $1, R9
	BEQ column
	ADD $1, R12
	CMP $16, R12
	BLT write
	ADD $64, R10
	B transpose

// Choose four panels. If one doesn't exist, reuse a valid address
// for its loads. Its predicate suppresses every store.
column:
	MOVD R1, R7
	MOVD R0, R9
	ADD R0<<6, R2, R11
	SUBS $16, R5, R10
	CSEL GT, R11, R2, R11
	WORD $0x25a517e1 // whilelt p1.s, xzr, x5
	WORD $0x25aa17e2 // whilelt p2.s, xzr, x10
	ADD R0<<6, R11, R13
	SUBS $32, R5, R10
	CSEL GT, R13, R11, R13
	WORD $0x25aa17e3 // whilelt p3.s, xzr, x10
	ADD R0<<6, R13, R14
	SUBS $48, R5, R10
	CSEL GT, R14, R13, R14
	WORD $0x25aa17e4 // whilelt p4.s, xzr, x10
	WORD $0xc00800ff // zero {za}

// Accumulate the outer products in the same order as the NEON kernel.
// Each tile holds 16x16 floats, each panel supplies one 16-float row.
product:
	WORD $0xa540a0e0 // ld1w {z0.s}, p0/z, [x7]
	WORD $0xa540a041 // ld1w {z1.s}, p0/z, [x2]
	WORD $0xa540a162 // ld1w {z2.s}, p0/z, [x11]
	WORD $0xa540a1a3 // ld1w {z3.s}, p0/z, [x13]
	WORD $0xa540a1c4 // ld1w {z4.s}, p0/z, [x14]
	WORD $0x80810000 // fmopa za0.s, p0/m, p0/m, z0.s, z1.s
	WORD $0x80820001 // fmopa za1.s, p0/m, p0/m, z0.s, z2.s
	WORD $0x80830002 // fmopa za2.s, p0/m, p0/m, z0.s, z3.s
	WORD $0x80840003 // fmopa za3.s, p0/m, p0/m, z0.s, z4.s
	ADD $64, R13
	ADD $64, R14
	ADD $64, R11
	ADD $64, R2
	ADD $64, R7
	SUBS $1, R9
	BNE product
	MOVD R3, R8
	MOVD ZR, R12

store:
	ADD $64, R8, R10
	WORD $0xe0bf0500 // st1w {za0h.s[w12, 0]}, p1, [x8]
	WORD $0xe0bf0944 // st1w {za1h.s[w12, 0]}, p2, [x10]
	ADD $128, R8, R10
	WORD $0xe0bf0d48 // st1w {za2h.s[w12, 0]}, p3, [x10]
	ADD $192, R8, R10
	WORD $0xe0bf114c // st1w {za3h.s[w12, 0]}, p4, [x10]
	ADD R4, R8
	ADD $1, R12
	CMP R6, R12
	BLT store
	MOVD R14, R2
	ADD $256, R3
	SUBS $64, R5
	BGT column
	WORD $0xd503467f // smstop
	RET
