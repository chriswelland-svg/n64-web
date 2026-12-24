ENTRY(start)
SECTIONS {
  . = 0x80001000;
  .text : { *(.text.start) *(.text*) *(.rodata*) *(.data*) *(.sdata*) }
  . = ALIGN(64);
  bss_start = .;
  .bss : { *(.bss*) *(.sbss*) *(COMMON) }
  bss_end = .;
  /DISCARD/ : { *(.reginfo) *(.MIPS*) *(.pdr) *(.comment) *(.gnu*) *(.note*) *(.eh_frame) }
}
