#include "textflag.h"

// Twelve vectors span a 3 x 64 print. Each unsigned product fits in
// 16 bits. Widen it again before adding, even for an all-255 print.
TEXT ·printDot(SB), NOSPLIT, $0-24
	MOVD a+0(FP), R0
	MOVD b+8(FP), R1
	MOVD $12, R2
	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V2.B16, V2.B16, V2.B16
	VEOR V3.B16, V3.B16, V3.B16
loop:
	VLD1.P 16(R0), [V4.B16]
	VLD1.P 16(R1), [V5.B16]
	VUMULL  V4.B8, V5.B8, V6.H8
	VUMULL2 V4.B16, V5.B16, V7.H8
	VUADDW  V6.H4, V0.S4, V0.S4
	VUADDW2 V6.H8, V1.S4, V1.S4
	VUADDW  V7.H4, V2.S4, V2.S4
	VUADDW2 V7.H8, V3.S4, V3.S4
	SUBS $1, R2
	BNE loop
	VADD V0.S4, V1.S4, V0.S4
	VADD V2.S4, V3.S4, V2.S4
	VADD V0.S4, V2.S4, V0.S4
	VADDV V0.S4, V0
	VMOV V0.S[0], R0
	MOVD R0, ret+16(FP)
	RET
