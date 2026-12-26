#include "textflag.h"

// func depthwiseAVX2(count, taps int, offsets *int, x, weights, y *float32)
TEXT ·depthwiseAVX2(SB), NOSPLIT, $0-48
	MOVQ count+0(FP), AX
	MOVQ taps+8(FP), BX
	MOVQ offsets+16(FP), CX
	MOVQ x+24(FP), SI
	MOVQ weights+32(FP), DX
	MOVQ y+40(FP), DI

lane:
	VXORPS Y0, Y0, Y0
	VXORPS Y1, Y1, Y1
	XORQ   R8, R8

tap:
	MOVQ        (CX)(R8*8), R9
	VMOVUPS     (SI)(R9*4), Y2
	VMOVUPS     32(SI)(R9*4), Y3
	VFMADD231PS (DX), Y2, Y0
	VFMADD231PS 32(DX), Y3, Y1
	ADDQ        $64, DX
	INCQ        R8
	CMPQ        R8, BX
	JLT         tap

	VMOVUPS Y0, (DI)
	VMOVUPS Y1, 32(DI)
	ADDQ    $64, DI
	ADDQ    $64, SI
	DECQ    AX
	JNZ     lane
	VZEROUPPER
	RET

// func reluAVX2(count int, x, bias *float32)
TEXT ·reluAVX2(SB), NOSPLIT, $0-24
	MOVQ   count+0(FP), AX
	MOVQ   x+8(FP), SI
	MOVQ   bias+16(FP), DX
	VXORPS Y7, Y7, Y7

loop:
	VMOVUPS (SI), Y0
	VMOVUPS 32(SI), Y1
	VADDPS  (DX), Y0, Y0
	VADDPS  32(DX), Y1, Y1
	VMAXPS  Y7, Y0, Y0
	VMAXPS  Y7, Y1, Y1
	VMOVUPS Y0, (SI)
	VMOVUPS Y1, 32(SI)
	ADDQ    $64, SI
	ADDQ    $64, DX
	DECQ    AX
	JNZ     loop
	VZEROUPPER
	RET

DATA swishBy<>+0(SB)/4, $0x40400000 // 3
DATA swishBy<>+4(SB)/4, $0x40c00000 // 6
DATA swishBy<>+8(SB)/4, $0x3e2aaaab // 1/6
GLOBL swishBy<>(SB), RODATA|NOPTR, $12

// func swishAVX2(count int, x, bias *float32)
TEXT ·swishAVX2(SB), NOSPLIT, $0-24
	MOVQ         count+0(FP), AX
	MOVQ         x+8(FP), SI
	MOVQ         bias+16(FP), DX
	VXORPS       Y7, Y7, Y7
	VBROADCASTSS swishBy<>+0(SB), Y6
	VBROADCASTSS swishBy<>+4(SB), Y5
	VBROADCASTSS swishBy<>+8(SB), Y4

loop:
	VMOVUPS (SI), Y0
	VMOVUPS 32(SI), Y1
	VADDPS  (DX), Y0, Y0
	VADDPS  32(DX), Y1, Y1
	VADDPS  Y6, Y0, Y2
	VADDPS  Y6, Y1, Y3
	VMAXPS  Y7, Y2, Y2
	VMAXPS  Y7, Y3, Y3
	VMINPS  Y5, Y2, Y2
	VMINPS  Y5, Y3, Y3
	VMULPS  Y4, Y2, Y2
	VMULPS  Y4, Y3, Y3
	VMULPS  Y2, Y0, Y0
	VMULPS  Y3, Y1, Y1
	VMOVUPS Y0, (SI)
	VMOVUPS Y1, 32(SI)
	ADDQ    $64, SI
	ADDQ    $64, DX
	DECQ    AX
	JNZ     loop
	VZEROUPPER
	RET

// func addAVX2(count int, x, y *float32)
TEXT ·addAVX2(SB), NOSPLIT, $0-24
	MOVQ count+0(FP), AX
	MOVQ x+8(FP), SI
	MOVQ y+16(FP), DX

loop:
	VMOVUPS (SI), Y0
	VMOVUPS 32(SI), Y1
	VADDPS  (DX), Y0, Y0
	VADDPS  32(DX), Y1, Y1
	VMOVUPS Y0, (SI)
	VMOVUPS Y1, 32(SI)
	ADDQ    $64, SI
	ADDQ    $64, DX
	DECQ    AX
	JNZ     loop
	VZEROUPPER
	RET
