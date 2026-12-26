#include "textflag.h"

// SSE2 is available on every amd64 target. Widen unsigned bytes before
// multiplying. Even 192 products of 255 by 255 fit in one 32-bit lane.
TEXT ·printDot(SB), NOSPLIT, $0-24
	MOVQ a+0(FP), AX
	MOVQ b+8(FP), BX
	MOVQ $12, CX
	PXOR X0, X0
	PXOR X1, X1
	PXOR X2, X2
loop:
	MOVOU (AX), X3
	MOVOU (BX), X4
	MOVO X3, X5
	MOVO X4, X6
	PUNPCKLBW X0, X3
	PUNPCKLBW X0, X4
	PUNPCKHBW X0, X5
	PUNPCKHBW X0, X6
	PMADDWL X4, X3
	PMADDWL X6, X5
	PADDL X3, X1
	PADDL X5, X2
	ADDQ $16, AX
	ADDQ $16, BX
	DECQ CX
	JNZ loop
	PADDL X2, X1
	MOVO X1, X2
	PSRLDQ $8, X2
	PADDL X2, X1
	MOVO X1, X2
	PSRLDQ $4, X2
	PADDL X2, X1
	MOVL X1, AX
	MOVQ AX, ret+16(FP)
	RET
