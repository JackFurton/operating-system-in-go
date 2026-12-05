/*
 * GoOS AArch64 Linker Script for QEMU `virt` machine.
 *
 * QEMU `virt` Physical Memory Map:
 *   0x0800_0000 - 0x0801_FFFF : GICv2 Distributor & CPU Interface
 *   0x0900_0000 - 0x0900_0FFF : PL011 UART0
 *   0x0902_0000 - 0x0902_0FFF : QEMU fw_cfg (for ramfb framebuffer)
 *   0x0A00_0000 - 0x0A00_3FFF : VirtIO MMIO slots (32 devices)
 *   0x4000_0000 - 0x400F_FFFF : Reserved (QEMU places Device Tree Blob at 0x4000_0000)
 *   0x4010_0000 - 0x4800_0000 : 127 MiB Usable Kernel RAM (with -m 128M)
 */

ENTRY(_start)

MEMORY
{
    RAM (rwx) : ORIGIN = 0x40100000, LENGTH = 127M
}

SECTIONS
{
    . = ORIGIN(RAM);

    _kernel_start = .;

    /* Entry code must come first so _start is at the load base */
    .text : ALIGN(4096)
    {
        KEEP(*(.text.boot))
        *(.text .text.*)
    } > RAM

    .rodata : ALIGN(4096)
    {
        *(.rodata .rodata.*)
    } > RAM

    .data : ALIGN(4096)
    {
        _data_start = .;
        *(.data .data.*)
        _data_end = .;
    } > RAM

    .bss (NOLOAD) : ALIGN(4096)
    {
        _bss_start = .;
        *(.bss .bss.*)
        *(COMMON)
        . = ALIGN(16);
        _bss_end = .;
    } > RAM

    /* 256 KiB boot/kernel stack (grows downward from _stack_top) */
    . = ALIGN(4096);
    _stack_bottom = .;
    . += 256K;
    . = ALIGN(16);
    _stack_top = .;

    /* 8 MiB Go runtime heap (managed by TinyGo runtime for slices/strings/maps) */
    . = ALIGN(4096);
    _go_heap_start = .;
    _go_heap_size = 8M;
    . += _go_heap_size;
    _go_heap_end = .;

    /* Everything from _pmm_start to _ram_end is managed by GoOS's own PMM & Kernel Heap */
    . = ALIGN(4096);
    _pmm_start = .;
    _kernel_end = .;

    _ram_start = 0x40000000;
    _ram_end   = 0x48000000; /* 128 MiB */

    /DISCARD/ :
    {
        *(.comment)
        *(.eh_frame*)
        *(.note*)
    }
}
