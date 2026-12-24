#!/bin/sh
# Makes test.z64. Needs Ubuntu's gcc-mips-linux-gnu.
set -e
cd "$(dirname "$0")"
out=${1:-test.z64}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mips-linux-gnu-gcc -march=vr4300 -mabi=32 -EB -mfix4300 -msoft-float -mno-abicalls -fno-pic -G0 -O1 -ffreestanding -nostdlib \
  -fno-builtin -fno-toplevel-reorder -ffunction-sections -fno-tree-loop-distribute-patterns -Wl,--build-id=none \
  -Wall -Wextra -T rom.ld main.c -o "$tmp/rom.elf"
mips-linux-gnu-objcopy -O binary "$tmp/rom.elf" "$tmp/code"
# A header the emulator accepts, boot code that jumps to the program, then the program.
python3 - "$tmp/code" "$out" <<'P'
import struct, sys
code = open(sys.argv[1], "rb").read()
header = struct.pack(">IIIIII8x20s7x4sB", 0x80371240, 0x0F, 0x80001000, 0x1444, 0x4E363457, 0x45425445, b"N64 WEB TEST", b"NTTE", 0)
start = 0x80001000
# Copies the program from the cartridge to memory with the cartridge's own DMA, then jumps to it.
boot = [0x3C08A460, 0x3C090000 | 0, 0x35291000, 0xAD090000, 0x3C091000, 0x35291000, 0xAD090004,
        0x3C090000 | (0xFFFFF >> 16), 0x35290000 | (0xFFFFF & 0xFFFF), 0xAD09000C,
        0x8D090010, 0x31290003, 0x1520FFFD, 0,
        0x3C1D803F, 0x37BDFFF0, 0x3C088000, 0x35081000, 0x01000008, 0]
rom = header.ljust(64, b"\0") + b"".join(struct.pack(">I", w) for w in boot)
rom = rom.ljust(0x1000, b"\0") + code
open(sys.argv[2], "wb").write(rom.ljust(1 << 20, b"\0") + bytes(4096))
P
