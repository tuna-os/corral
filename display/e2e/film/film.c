/* A guest that shows a film: a picture of 1920x1080 with letters, and in the
 * middle of it an area of 1280x720 that moves after a key press and then rests.
 * QEMU starts it with -kernel. See ../film.sh. */
typedef unsigned int u32;
typedef unsigned short u16;
typedef unsigned char u8;

__attribute__((section(".multiboot"), used)) static const u32 header[] = {
    0x1badb002, 0, -0x1badb002u};

enum { W = 1920, H = 1080, FRAMES = 500 };

static void out16(u16 port, u16 v) { __asm__ volatile("outw %0, %1" ::"a"(v), "Nd"(port)); }
static void out32(u16 port, u32 v) { __asm__ volatile("outl %0, %1" ::"a"(v), "Nd"(port)); }
static u32 in32(u16 port) { u32 v; __asm__ volatile("inl %1, %0" : "=a"(v) : "Nd"(port)); return v; }
static u8 in8(u16 port) { u8 v; __asm__ volatile("inb %1, %0" : "=a"(v) : "Nd"(port)); return v; }

/* The registers of QEMU's standard VGA. */
static void vbe(u16 index, u16 value) { out16(0x1ce, index); out16(0x1cf, value); }

static u32 *screen(void) {
    for (u32 slot = 0; slot < 32; slot++) {
        u32 at = 0x80000000u | slot << 11;
        out32(0xcf8, at);
        u32 id = in32(0xcfc);
        /* The second is virtio-vga, which is the same until a driver starts it. */
        if (id == 0x11111234 || id == 0x10501af4) {
            out32(0xcf8, at | 0x10);
            return (u32 *)(in32(0xcfc) & ~15u);
        }
    }
    for (;;) __asm__ volatile("hlt");
}

/* Up and down between 30 and 225. */
static u32 wave(u32 v) { v %= 390; return 30 + (v < 195 ? v : 390 - v); }

/* Bent lines, which run lengths and differences of rows do not make small. */
static void film(u32 *fb, u32 t) {
    for (u32 y = 180; y < 900; y++)
        for (u32 x = 320; x < 1600; x++)
            fb[y * W + x] = wave((x * x + y * y) / 1024 + t * 6) << 16 |
                            wave((x * x + y * 300) / 1024 + t * 4) << 8 |
                            wave((x * 500 + y * y) / 1024 + t * 9);
}

__attribute__((section(".start"), used, naked)) void _start(void) {
    __asm__ volatile("mov $0x90000, %esp\n call run");
}

__attribute__((used)) void run(void) {
    u32 *fb = screen();
    vbe(4, 0);
    vbe(1, W);
    vbe(2, H);
    vbe(3, 32);
    vbe(4, 0x41);
    for (u32 y = 0; y < H; y++)
        for (u32 x = 0; x < W; x++) {
            u32 letter = (y / 16 * 7919 + x / 8 * 104729) % 97;
            u32 on = y % 16 < 11 && letter > 30 && letter * (y % 16 + 3) * (x % 8 + 5) % 5 < 2;
            fb[y * W + x] = on ? 0x281e14 : 0xfafafa;
        }
    u32 t = 0;
    for (;;) {
        film(fb, t);
        if (t % FRAMES == 0) {
            /* A key goes down. */
            while (!(in8(0x64) & 1) || in8(0x60) & 0x80) __asm__ volatile("pause");
        }
        t++;
    }
}
