//go:build darwin && !ios

#include "textflag.h"

TEXT jumpDlopen<>(SB),NOSPLIT,$0-0
	JMP scdns_dlopen(SB)
GLOBL ·addrDlopen(SB), RODATA, $8
DATA ·addrDlopen(SB)/8, $jumpDlopen<>(SB)

TEXT jumpDlsym<>(SB),NOSPLIT,$0-0
	JMP scdns_dlsym(SB)
GLOBL ·addrDlsym(SB), RODATA, $8
DATA ·addrDlsym(SB)/8, $jumpDlsym<>(SB)
