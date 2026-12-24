// A tiny N64 program for testing the server without a game. It has no code or data from anyone else.
//
// The screen is dark blue. A turns it red, B green, Start white. The stick moves a white square.
// It hums all the time. A row of blocks at the top shows how many times it has been saved: pressing
// Z adds one, in cartridge memory (EEPROM), so the count has to survive a restart.
typedef unsigned int u32;
typedef unsigned short u16;
typedef unsigned char u8;
typedef signed char s8;
#define IO(address) (*(volatile u32 *)(0xA0000000u | (address)))
#define PHYSICAL(p) ((u32)(p) & 0x1FFFFFFF)
#define UNCACHED(p) ((void *)((u32)(p) | 0x20000000))

#define W 320
#define H 240
static u16 screens[2][W * H] __attribute__((aligned(64)));
static u16 hum[2][736 * 2] __attribute__((aligned(64)));
static u8 pif_block[64] __attribute__((aligned(64)));

// Sends a command to the controllers or the cartridge's EEPROM, and waits for the answer.
static void pif(const u8 *bytes, int size) {
  volatile u32 *block = UNCACHED(pif_block);
  for (int i = 0; i < 16; i++) {
    u32 word = 0;
    for (int k = 0; k < 4; k++) word = word << 8 | (i * 4 + k < size ? bytes[i * 4 + k] : 0);
    block[i] = word;
  }
  block[15] |= 1;
  IO(0x04800000) = PHYSICAL(pif_block);
  IO(0x04800010) = 0x1FC007C0;
  while (IO(0x04800018) & 3);
  IO(0x04800000) = PHYSICAL(pif_block);
  IO(0x04800004) = 0x1FC007C0;
  while (IO(0x04800018) & 3);
}

static u32 count(void) {
  u32 c;
  __asm__ volatile("mfc0 %0, $9" : "=r"(c));
  return c;
}

static const u8 *answer(void) { return UNCACHED(pif_block); }

static u8 load_saves(void) {
  const u8 ask[] = {0, 0, 0, 0, 2, 8, 4, 0, 255, 255, 255, 255, 255, 255, 255, 255, 0xFE};
  pif(ask, sizeof ask);
  return answer()[8] == 0xA5 ? answer()[9] : 0;
}

static void store_saves(u8 saves) {
  const u8 ask[] = {0, 0, 0, 0, 10, 1, 5, 0, 0xA5, saves, 0, 0, 0, 0, 0, 0, 255, 0xFE};
  pif(ask, sizeof ask);
}

static void box(u16 *screen, int x, int y, int w, int h, u16 color) {
  for (int row = y; row < y + h; row++)
    for (int column = x; column < x + w; column++) screen[row * W + column] = color;
}

__attribute__((section(".text.start"))) void start(void) {
  extern u8 bss_start[], bss_end[];
  for (volatile u8 *p = UNCACHED(bss_start); p < (volatile u8 *)UNCACHED(bss_end); p++) *p = 0;

  static const u32 video[] = {0x3202, 0, W, 2, 0, 0x3E52239, 525, 0xC15, 0xC150C15, 0x6C02EC, 0x2501FF, 0xE0204, 0x200, 0x400};
  for (int i = 0; i < 14; i++) IO(0x04400000 + i * 4) = i == 1 ? PHYSICAL(screens[0]) : video[i];
  IO(0x04500010) = 48681812 / 44100 - 1;
  IO(0x04500014) = 15;
  IO(0x04500008) = 1;
  for (int b = 0; b < 2; b++)
    for (int i = 0; i < 736; i++) // 736 is 8 waves of 92 samples, about 479 Hz
      ((volatile u16 *)UNCACHED(hum[b]))[i * 2] = ((volatile u16 *)UNCACHED(hum[b]))[i * 2 + 1] = i % 92 < 46 ? 4000 : (u16)-4000;

  u8 saves = load_saves();
  int held = 0;
  for (u32 frame = 0;; frame++) {
    const u8 ask[] = {255, 1, 4, 1, 255, 255, 255, 255, 0xFE};
    pif(ask, sizeof ask);
    u16 buttons = answer()[4] << 8 | answer()[5];
    int x = (s8)answer()[6], y = (s8)answer()[7];
    int z = buttons & 0x2000;
    if (z && !held) {
      store_saves(++saves);
      u32 since = count();
      while (count() - since < 46875 * 20); // the chip needs a few ms
    }
    held = z;

    u16 *screen = UNCACHED(screens[frame & 1]);
    u16 back = buttons & 0x8000 ? 0xF801 : buttons & 0x4000 ? 0x07C1 : buttons & 0x1000 ? 0xFFFF : 0x0011;
    box(screen, 0, 0, W, H, back);
    for (int i = 0; i < saves && i < 14; i++) box(screen, 20 + i * 20, 20, 12, 12, 0xFFC1);
    box(screen, 150 + x, 130 - y, 20, 20, 0xFFFF);
    IO(0x04400004) = PHYSICAL(screen);

    while (IO(0x0450000C) & 0x80000000);
    IO(0x04500000) = PHYSICAL(hum[frame & 1]);
    IO(0x04500004) = sizeof hum[0];
    while (IO(0x04400010) >= 0x1E0);
    while (IO(0x04400010) < 0x1E0);
  }
}
