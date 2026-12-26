// Cookie Shim trap entry (x86-64). See docs/adr/0009-x86-64-runtime-domain.md.
//
// The stock Go runtime runs in ring 0. Interrupts and exceptions switch to
// the CPU's trap stack by the TSS (IST 1): the hardware's frame is pushed at
// its top, in a part (trapFrameRoom) that nothing else uses, and is copied to
// the current thread's context at once. SYSCALL, which works in ring 0 as in
// ring 3, switches nothing: the code below does. The Go dispatcher (nosplit,
// no allocation, verified by cmd/shimcheck) may then choose another thread
// (PC_THREAD) before restoreCtx leaves with IRETQ.
//
// In ring 0 GS is the CPU's block (cpuBlock), always; SWAPGS happens only at
// the border to ring 3. An interrupt frame says where it came from (CS); at
// SYSCALL the return address does: ring 3 has no code in the upper half and
// the runtime domain has none in the lower.
//
// PC_INTRAP is set while the shim runs: an exception then is a nested fault,
// fatal, on the emergency stack. The one exception is an interrupt that ends
// the wait in WFI (PC_IDLE): it is only recorded, as are all the others.

#include "textflag.h"
#include "ctx_amd64.h"

// Interrupt gates: 256 entries of 16 bytes. Those without an error code push
// a 0 in its place (PUSHQ $0, then PUSHQ $vector, as bytes: the assembler
// would add up the pushes of all entries).
TEXT ·vectors(SB),NOSPLIT|NOFRAME,$0
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $0
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $1
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $2
	JMP	·paranoidEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $3
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $4
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $5
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $6
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $7
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $8
	JMP	·paranoidEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $9
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $10
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $11
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $12
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $13
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $14
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $15
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $16
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $17
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $18
	JMP	·paranoidEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $19
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $20
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $21
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $22
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $23
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $24
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $25
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $26
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $27
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $28
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $29
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $30
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $31
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $32
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $33
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $34
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $35
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $36
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $37
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $38
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $39
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $40
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $41
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $42
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $43
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $44
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $45
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $46
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $47
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $48
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $49
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $50
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $51
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $52
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $53
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $54
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $55
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $56
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $57
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $58
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $59
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $60
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $61
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $62
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $63
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $64
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $65
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $66
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $67
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $68
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $69
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $70
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $71
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $72
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $73
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $74
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $75
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $76
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $77
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $78
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $79
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $80
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $81
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $82
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $83
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $84
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $85
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $86
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $87
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $88
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $89
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $90
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $91
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $92
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $93
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $94
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $95
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $96
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $97
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $98
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $99
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $100
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $101
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $102
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $103
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $104
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $105
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $106
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $107
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $108
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $109
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $110
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $111
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $112
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $113
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $114
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $115
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $116
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $117
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $118
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $119
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $120
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $121
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $122
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $123
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $124
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $125
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $126
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x6a; BYTE $127
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $128
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $129
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $130
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $131
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $132
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $133
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $134
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $135
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $136
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $137
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $138
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $139
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $140
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $141
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $142
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $143
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $144
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $145
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $146
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $147
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $148
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $149
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $150
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $151
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $152
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $153
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $154
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $155
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $156
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $157
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $158
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $159
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $160
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $161
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $162
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $163
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $164
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $165
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $166
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $167
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $168
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $169
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $170
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $171
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $172
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $173
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $174
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $175
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $176
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $177
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $178
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $179
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $180
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $181
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $182
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $183
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $184
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $185
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $186
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $187
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $188
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $189
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $190
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $191
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $192
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $193
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $194
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $195
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $196
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $197
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $198
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $199
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $200
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $201
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $202
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $203
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $204
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $205
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $206
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $207
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $208
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $209
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $210
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $211
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $212
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $213
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $214
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $215
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $216
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $217
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $218
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $219
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $220
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $221
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $222
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $223
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $224
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $225
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $226
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $227
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $228
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $229
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $230
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $231
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $232
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $233
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $234
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $235
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $236
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $237
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $238
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $239
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $240
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $241
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $242
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $243
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $244
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $245
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $246
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $247
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $248
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $249
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $250
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $251
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $252
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $253
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $254
	JMP	·commonEntry(SB)
	PCALIGN	$16
	BYTE	$0x6a; BYTE $0
	BYTE	$0x68; LONG $255
	JMP	·commonEntry(SB)

// func vectorsPC() uintptr
TEXT ·vectorsPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·vectors(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// SAVE_REGS stores what SYSCALL and the gates leave in registers, except
// AX (in PC_SCRATCH) and the frame's, to the context at AX.
#define SAVE_REGS \
	MOVQ	BX, CTX_BX(AX); \
	MOVQ	CX, CTX_CX(AX); \
	MOVQ	DX, CTX_DX(AX); \
	MOVQ	SI, CTX_SI(AX); \
	MOVQ	DI, CTX_DI(AX); \
	MOVQ	BP, CTX_BP(AX); \
	MOVQ	R8, CTX_R8(AX); \
	MOVQ	R9, CTX_R9(AX); \
	MOVQ	R10, CTX_R10(AX); \
	MOVQ	R11, CTX_R11(AX); \
	MOVQ	R12, CTX_R12(AX); \
	MOVQ	R13, CTX_R13(AX); \
	MOVQ	R14, CTX_R14(AX); \
	MOVQ	R15, CTX_R15(AX); \
	MOVQ	PC_SCRATCH(GS), BX; \
	MOVQ	BX, CTX_AX(AX)

// SAVE_FRAME moves the gate's frame (vector, error code, RIP, CS, RFLAGS,
// RSP, SS) to the context at AX; BX = vector.
#define SAVE_FRAME \
	POPQ	BX; \
	MOVQ	BX, CTX_VEC(AX); \
	POPQ	CX; \
	MOVQ	CX, CTX_ERR(AX); \
	POPQ	CX; \
	MOVQ	CX, CTX_PC(AX); \
	POPQ	CX; \
	ANDL	$3, CX; \
	MOVQ	CX, CTX_RING(AX); \
	POPQ	CX; \
	MOVQ	CX, CTX_FLAGS(AX); \
	POPQ	CX; \
	MOVQ	CX, CTX_SP(AX); \
	MOVQ	CR2, CX; \
	MOVQ	CX, CTX_CR2(AX)

// commonEntry: SP = the gate's frame with the vector and the error code.
TEXT ·commonEntry(SB),NOSPLIT|NOFRAME,$0
	CLD
	TESTL	$3, 24(SP)
	JZ	ring0
	SWAPGS
ring0:
	CMPL	PC_SMAP(GS), $0
	JEQ	nosmap
	CLAC	// interrupted in a user copy
nosmap:
	CMPL	0(SP), $VEC_TLB
	JEQ	tlb
	CMPL	PC_INTRAP(GS), $0
	JNE	intrap
	MOVL	$1, PC_INTRAP(GS)
	MOVQ	AX, PC_SCRATCH(GS)
	MOVQ	PC_THREAD(GS), AX
	SAVE_REGS
	SAVE_FRAME
	XORL	DI, DI	// KIND_SYNC
	CMPL	BX, $32
	JLT	kind
	BTSQ	BX, PC_PENDING(GS)
	MOVL	$KIND_IRQ, DI
kind:
	JMP	·enterShim(SB)
intrap:
	CMPL	PC_IDLE(GS), $0
	JEQ	nested
	CMPL	0(SP), $32
	JLT	nested
	PUSHQ	AX	// WFI (or the instructions beside its HLT)
	MOVQ	8(SP), AX
	BTSQ	AX, PC_PENDING(GS)
	POPQ	AX
	ADDQ	$16, SP
	IRETQ
nested:
	JMP	·nestedEntry(SB)

	// Another CPU changed mappings and waits (mmu_amd64.go). If this CPU has
	// answered from flushPoll already there is nothing left to do.
tlb:
	PUSHQ	AX
	PUSHQ	CX
	PUSHQ	DX
	CMPL	PC_FLUSH(GS), $0
	JEQ	eoi
	MOVQ	·flushN(SB), CX
	CMPQ	CX, $-2
	JEQ	everything
	TESTQ	CX, CX
	JLT	notglobal
	JZ	flushed
	MOVQ	$·flushVAs(SB), DX
page:
	MOVQ	-8(DX)(CX*8), AX
	INVLPG	(AX)
	DECQ	CX
	JNZ	page
	JMP	flushed
notglobal:
	MOVQ	CR3, AX
	MOVQ	AX, CR3
	JMP	flushed
everything:
	MOVQ	CR4, AX
	MOVQ	AX, CX
	ANDQ	$~0x80, CX	// PGE
	MOVQ	CX, CR4
	MOVQ	AX, CR4
flushed:
	MOVL	$0, PC_FLUSH(GS)
eoi:
	XORL	AX, AX
	MOVQ	·eoiVA(SB), DX
	TESTQ	DX, DX
	JZ	x2
	MOVL	AX, (DX)
	JMP	acked
x2:
	MOVL	$0x80b, CX
	XORL	DX, DX
	WRMSR
acked:
	POPQ	DX
	POPQ	CX
	POPQ	AX
	TESTL	$3, 24(SP)
	JZ	back
	SWAPGS
back:
	ADDQ	$16, SP
	IRETQ

// paranoidEntry: NMI, double fault and machine check can come between a
// change of ring and its SWAPGS: whose GS it is shows in its base. None of
// them is recovered from.
TEXT ·paranoidEntry(SB),NOSPLIT|NOFRAME,$0
	CLD
	PUSHQ	AX
	PUSHQ	CX
	PUSHQ	DX
	MOVL	$MSR_GS_BASE, CX
	RDMSR
	TESTL	DX, DX
	JLT	ours
	SWAPGS
ours:
	POPQ	DX
	POPQ	CX
	POPQ	AX
	JMP	·nestedEntry(SB)

// nestedEntry: fatal; the state goes to the CPU's nested context.
TEXT ·nestedEntry(SB),NOSPLIT|NOFRAME,$0
	MOVQ	AX, PC_SCRATCH(GS)
	MOVQ	PC_NESTED(GS), AX
	SAVE_REGS
	SAVE_FRAME
	MOVQ	AX, SI
	MOVQ	PC_EMERG(GS), SP
	CALL	·shimFS(SB)
	SUBQ	$16, SP
	MOVQ	$KIND_NESTED, 0(SP)
	MOVQ	SI, 8(SP)
	CALL	·trapDispatch(SB)
	INT	$3	// not reached

// shimFS gives the shim's compiled code a thread-local g to load (it uses
// none): the CPU's own. Changes AX, CX, DX.
TEXT ·shimFS(SB),NOSPLIT|NOFRAME,$0
	MOVQ	PC_CPU(GS), AX
	SHLQ	$8, AX	// * PC_SIZE
	MOVQ	$·cpuBlocks+PC_TLS+8(SB), CX
	ADDQ	CX, AX
	CMPQ	AX, PC_FS(GS)
	JEQ	loaded
	MOVQ	AX, PC_FS(GS)
	MOVQ	AX, DX
	SHRQ	$32, DX
	MOVL	$MSR_FS_BASE, CX
	WRMSR
loaded:
	RET

// syscallEntry: CX = return address, R11 = RFLAGS, interrupts off, SP still
// the caller's.
TEXT ·syscallEntry(SB),NOSPLIT|NOFRAME,$0
	TESTQ	CX, CX
	JLT	ring0
	SWAPGS
ring0:
	MOVL	$1, PC_INTRAP(GS)
	MOVQ	AX, PC_SCRATCH(GS)
	MOVQ	PC_THREAD(GS), AX
	MOVQ	SP, CTX_SP(AX)
	MOVQ	PC_STACK(GS), SP
	SAVE_REGS	// BX = the number
	MOVQ	BX, CTX_ORIGAX(AX)
	MOVQ	CX, CTX_PC(AX)
	MOVQ	R11, CTX_FLAGS(AX)
	MOVQ	$VEC_SYSCALL, CTX_VEC(AX)
	XORL	BX, BX
	TESTQ	CX, CX
	JLT	ringset
	MOVL	$3, BX
ringset:
	MOVQ	BX, CTX_RING(AX)
	XORL	DI, DI	// KIND_SYNC
	JMP	·enterShim(SB)

// func syscallEntryPC() uintptr
TEXT ·syscallEntryPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·syscallEntry(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// enterShim: AX = context, its registers saved; DI = kind without the ring.
TEXT ·enterShim(SB),NOSPLIT|NOFRAME,$0
	MOVQ	PC_STACK(GS), SP
	MOVQ	AX, SI
	LEAQ	(CTX_FX+63)(SI), BX
	ANDQ	$~63, BX
	MOVL	·xcr0(SB), AX
	XORL	DX, DX
	XSAVE64	(BX)
	CMPQ	CTX_RING(SI), $0
	JEQ	kernel
	ADDL	$KIND_USER, DI
	CALL	·shimFS(SB)
kernel:
	SUBQ	$16, SP
	MOVQ	DI, 0(SP)
	MOVQ	SI, 8(SP)
	CALL	·trapDispatch(SB)
	JMP	·restoreCtx(SB)

// restoreCtx resumes the thread PC_THREAD designates.
TEXT ·restoreCtx(SB),NOSPLIT|NOFRAME,$0
	MOVQ	PC_STACK(GS), SP
	MOVQ	PC_THREAD(GS), SI
	MOVQ	CTX_TLS(SI), AX
	CMPQ	AX, PC_FS(GS)
	JEQ	fsloaded
	MOVQ	AX, PC_FS(GS)
	MOVQ	AX, DX
	SHRQ	$32, DX
	MOVL	$MSR_FS_BASE, CX
	WRMSR
fsloaded:
	MOVL	$0x10, R8	// CS, SS of ring 0
	MOVL	$0x18, R9
	CMPQ	CTX_RING(SI), $0
	JEQ	kernel
	MOVL	$0x33, R8	// and of ring 3
	MOVL	$0x2b, R9
	MOVQ	CTX_GSBASE(SI), AX
	MOVQ	PC_GSUSER(GS), CX	// (a program can make its base 0 itself: only 0 is known)
	ORQ	AX, CX
	JZ	kernel
	MOVQ	AX, PC_GSUSER(GS)
	MOVQ	AX, DX
	SHRQ	$32, DX
	MOVL	$MSR_KERNEL_GS, CX
	WRMSR
kernel:
	LEAQ	(CTX_FX+63)(SI), BX
	ANDQ	$~63, BX
	MOVL	·xcr0(SB), AX
	XORL	DX, DX
	XRSTOR64	(BX)
	PUSHQ	R9
	PUSHQ	CTX_SP(SI)
	PUSHQ	CTX_FLAGS(SI)
	PUSHQ	R8
	PUSHQ	CTX_PC(SI)
	MOVL	$0, PC_INTRAP(GS)
	CMPQ	CTX_RING(SI), $0
	MOVQ	CTX_AX(SI), AX
	MOVQ	CTX_BX(SI), BX
	MOVQ	CTX_CX(SI), CX
	MOVQ	CTX_DX(SI), DX
	MOVQ	CTX_DI(SI), DI
	MOVQ	CTX_BP(SI), BP
	MOVQ	CTX_R8(SI), R8
	MOVQ	CTX_R9(SI), R9
	MOVQ	CTX_R10(SI), R10
	MOVQ	CTX_R11(SI), R11
	MOVQ	CTX_R12(SI), R12
	MOVQ	CTX_R13(SI), R13
	MOVQ	CTX_R14(SI), R14
	MOVQ	CTX_R15(SI), R15
	MOVQ	CTX_SI(SI), SI
	JEQ	leave	// (the comparison's flags: MOV keeps them)
	SWAPGS
leave:
	IRETQ

// CPUBLOCK makes GS and FS those of the CPU whose number is in DI. Changes
// AX, CX, DX, R8.
#define CPUBLOCK \
	MOVQ	DI, R8; \
	SHLQ	$8, R8; \
	MOVQ	$·cpuBlocks(SB), AX; \
	ADDQ	AX, R8; \
	MOVQ	R8, AX; \
	MOVQ	R8, DX; \
	SHRQ	$32, DX; \
	MOVL	$MSR_GS_BASE, CX; \
	WRMSR; \
	MOVQ	DI, PC_CPU(GS); \
	MOVL	$1, PC_INTRAP(GS); \
	MOVQ	$0, PC_FS(GS); \
	CALL	·shimFS(SB)

// bootEntry is called by the boot stub with its page tables, on the boot
// stack (physmap), DI = bootinfo VA. It runs the nosplit bootInit, then the
// first thread, which starts at the stock Go ELF's entry point.
TEXT ·bootEntry(SB),NOSPLIT|NOFRAME,$0
	CLD
	MOVQ	DI, BX
	XORL	DI, DI
	CPUBLOCK
	SUBQ	$16, SP
	MOVQ	BX, 0(SP)
	CALL	·bootInit(SB)
	MOVQ	8(SP), AX
	TESTQ	AX, AX
	JNZ	bootfail
	JMP	·restoreCtx(SB)
bootfail:
	CLI
	HLT
	JMP	bootfail

// secondaryEntry: the trampoline (boot.S) jumps here with page tables of its
// own, DI = CPU index and SP = its trap stack. secondaryMain returns once a
// thread has been scheduled onto this CPU.
TEXT ·secondaryEntry(SB),NOSPLIT|NOFRAME,$0
	CLD
	MOVQ	·rtRoot(SB), AX
	MOVQ	AX, CR3
	CPUBLOCK
	SUBQ	$8, SP
	MOVQ	DI, 0(SP)
	CALL	·secondaryMain(SB)
	JMP	·restoreCtx(SB)

// func secondaryEntryPC() uintptr
TEXT ·secondaryEntryPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·secondaryEntry(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// finalSwitch abandons the current (possibly deep) stack, switches to the
// dedicated final stack and runs finalMain. Never returns. The indirect call
// is deliberate: the stack is reset, so the caller's nosplit depth does not
// accumulate (cmd/shimcheck allowlists exactly this edge).
TEXT ·finalSwitch(SB),NOSPLIT|NOFRAME,$0
	CLI
	MOVL	$1, PC_INTRAP(GS)
	MOVQ	$·finalStack+16384(SB), SP
	MOVQ	$·finalMain(SB), AX
	CALL	AX
finalhang:
	CLI
	HLT
	JMP	finalhang

// vdsoText is the code of the vDSO's __vdso_clock_gettime (vdso.go): it is
// copied into the vDSO page and runs there, so it is position independent
// and finds its data block at a fixed distance before itself. The stock
// runtime calls it with the C ABI: DI = clockid, SI = *timespec, result in
// AX; it uses AX, CX, DX, R8-R11 and no stack. The clocks the shim computes
// from the time stamp counter alone (sysClockGettimeImpl: REALTIME[_COARSE],
// MONOTONIC[_RAW|_COARSE], BOOTTIME) are read here with exactly its
// arithmetic (ticksToNs); any other id makes the real clock_gettime call.
// The eight bytes after the last RET mark the end of the code for the copy.
TEXT ·vdsoText(SB),NOSPLIT|NOFRAME,$0-0
	// LEAQ -0x107(PC), R8: 0x100 before vdsoText (this is 7 bytes long)
	BYTE	$0x4c; BYTE $0x8d; BYTE $0x05; LONG $0xfffffef9
	CMPL	DI, $7
	JHI	fallback	// unsigned: also every negative (CPU-clock) id
	CMPL	DI, $2
	JEQ	fallback	// CLOCK_PROCESS_CPUTIME_ID
	CMPL	DI, $3
	JEQ	fallback	// CLOCK_THREAD_CPUTIME_ID
	LFENCE
	RDTSC
	SHLQ	$32, DX
	ORQ	DX, AX
	SUBQ	0(R8), AX	// ticks since boot
	MOVQ	8(R8), CX	// counter frequency
	XORL	DX, DX
	DIVQ	CX
	MOVQ	AX, R9		// s = ticks / freq
	MOVQ	DX, AX		// r = ticks - s*freq
	MOVQ	$1000000000, R10
	MULQ	R10
	DIVQ	CX		// r*1e9 / freq
	IMULQ	R10, R9
	ADDQ	R9, AX		// ns = s*1e9 + r*1e9/freq
	TESTL	DI, DI
	JZ	realtime
	CMPL	DI, $5
	JNE	store
realtime:
	ADDQ	16(R8), AX
store:
	XORL	DX, DX
	DIVQ	R10
	MOVQ	AX, 0(SI)	// tv_sec
	MOVQ	DX, 8(SI)	// tv_nsec
	XORL	AX, AX
	RET
fallback:
	MOVL	$228, AX	// clock_gettime
	SYSCALL
	RET
	LONG	$0x1c000b0f	// vdsoEndMark
	LONG	$0x51c0d1c0

// func vdsoTextPC() uintptr
TEXT ·vdsoTextPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·vdsoText(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func vdsoCallAt(fn uintptr, id int64, ts *[2]int64) int64  -- host test:
// calls the copied vDSO code as the runtime does (C ABI)
TEXT ·vdsoCallAt(SB),NOSPLIT,$16-32
	MOVQ	fn+0(FP), AX
	MOVQ	id+8(FP), DI
	MOVQ	ts+16(FP), SI
	CALL	AX
	MOVQ	AX, ret+24(FP)
	RET
