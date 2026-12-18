/* Cookie boot stub layout. Linked at 0; the code is position independent. */
ENTRY(_head)
SECTIONS
{
	. = 0;
	.text : ALIGN(4096) {
		*(.text.head)
		*(.text .text.*)
	}
	.rodata : ALIGN(16) { *(.rodata .rodata.*) }
	.data : ALIGN(4096) { *(.data .data.*) }
	/DISCARD/ : { *(.comment) *(.note*) *(.ARM.attributes) }
}
