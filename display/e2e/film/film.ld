ENTRY(_start)
SECTIONS {
  . = 0x100000;
  .text : { *(.multiboot) *(.start) *(.text*) *(.rodata*) }
  .data : { *(.data*) *(.bss*) }
  /DISCARD/ : { *(.note*) *(.comment) *(.eh_frame*) }
}
