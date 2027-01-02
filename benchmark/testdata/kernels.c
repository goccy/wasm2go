// What programs that convert images spend their time in. Each function takes the
// number of times that it goes over the pictures that setup has made.
//
// Compiled to kernels.wasm, together with scalar.c, with
//
//	clang --target=wasm32 -O3 -fno-builtin -msimd128 -c kernels.c
//	clang --target=wasm32 -O3 -fno-builtin -c scalar.c
//	clang --target=wasm32 -O3 -nostdlib -Wl,--no-entry -Wl,--strip-all \
//		-o kernels.wasm kernels.o scalar.o
//
// The last one runs wasm-opt if it is in the PATH. The file here is of clang
// 22.1.0 of wasi-sdk and of version 129 of wasm-opt.

#include <stdint.h>
#include <wasm_simd128.h>

#define EXPORT(name) __attribute__((export_name(#name)))

enum { W = 256, H = 256, TAPS = 8 };

static uint8_t picture[H][W * 4];
static uint8_t other[H][W * 4];
static int16_t residuals[H * W];
static int32_t coefficients[H * W];
static int16_t weights[W][TAPS];

// What the functions write.
static struct {
	uint8_t scaled[H][W * 4], blended[H][W * 4], predicted[H + 1][W * 4], planes[3][H][W];
	int32_t transformed[H * W];
	int16_t levels[H * W];
	uint32_t last, places, costs;
} results;
extern uint32_t answer; // of the functions in scalar.c

// setup makes the pictures: smooth, with some noise.
EXPORT(setup) void setup(void) {
	uint32_t noise = 1;
	for (int y = 0; y < H; y++)
		for (int x = 0; x < W; x++)
			for (int c = 0; c < 4; c++) {
				noise = noise * 1664525 + 1013904223;
				picture[y][x * 4 + c] = x * (c + 1) / 2 + y + (noise >> 28);
				other[y][x * 4 + c] = x * (c + 1) / 2 + y * 2 + (noise >> 20 & 15);
			}
	for (int i = 0; i < H * W; i++) {
		noise = noise * 1664525 + 1013904223;
		residuals[i] = (int16_t)(noise >> 23) - 256;
		coefficients[i] = (int32_t)noise >> (12 + (i & 63) / 4);
	}
	for (int x = 0; x < W; x++)
		for (int t = 0; t < TAPS; t++)
			weights[x][t] = (t < TAPS / 2 ? t + 1 : TAPS - t) * 800 + (x * t & 63);
}

// sum returns a sum of what all of the functions wrote.
EXPORT(sum) uint32_t sum(void) {
	uint32_t total = answer;
	for (uint32_t i = 0; i < sizeof results / 4; i++) {
		total = (total ^ ((const uint32_t *)&results)[i]) * 1664525;
		total ^= total >> 15;
	}
	return total;
}

// scale_rows makes every row half as wide. A pixel is a weighted sum of eight.
EXPORT(scale_rows) void scale_rows(uint32_t rounds) {
	const v128_t zero = wasm_i32x4_splat(0), half = wasm_i32x4_splat(1 << 13);
	while (rounds--)
		for (int y = 0; y < H; y++)
			for (int x = 0; x < W / 2 - TAPS / 2; x++) {
				const uint8_t *from = &picture[y][x * 8];
				v128_t total = half;
				for (int t = 0; t < TAPS; t += 4) {
					v128_t pixels = wasm_v128_load(from + t * 4);
					v128_t w = wasm_v128_load64_zero(&weights[x][t]);
					v128_t low = wasm_i8x16_shuffle(pixels, zero, 0, 16, 4, 16, 1, 16, 5, 16, 2, 16, 6, 16, 3, 16, 7, 16);
					v128_t high = wasm_i8x16_shuffle(pixels, zero, 8, 16, 12, 16, 9, 16, 13, 16, 10, 16, 14, 16, 11, 16, 15, 16);
					total = wasm_i32x4_add(total, wasm_i32x4_dot_i16x8(low, wasm_i32x4_shuffle(w, w, 0, 0, 0, 0)));
					total = wasm_i32x4_add(total, wasm_i32x4_dot_i16x8(high, wasm_i32x4_shuffle(w, w, 1, 1, 1, 1)));
				}
				total = wasm_i32x4_shr(total, 14);
				total = wasm_i16x8_narrow_i32x4(total, total);
				wasm_v128_store32_lane(&results.scaled[y][x * 4], wasm_u8x16_narrow_i16x8(total, total), 0);
			}
}

// scale_columns makes every column half as high, four of them at a time.
EXPORT(scale_columns) void scale_columns(uint32_t rounds) {
	while (rounds--)
		for (int y = 0; y < H / 2 - TAPS / 2; y++)
			for (int x = 0; x < W * 4; x += 16) {
				v128_t a = wasm_i32x4_splat(1 << 13), b = a, c = a, d = a;
				for (int t = 0; t < TAPS; t++) {
					v128_t v = wasm_v128_load(&picture[y * 2 + t][x]);
					v128_t w = wasm_i16x8_splat(weights[y][t]);
					v128_t low = wasm_u16x8_extend_low_u8x16(v), high = wasm_u16x8_extend_high_u8x16(v);
					a = wasm_i32x4_add(a, wasm_i32x4_extmul_low_i16x8(low, w));
					b = wasm_i32x4_add(b, wasm_i32x4_extmul_high_i16x8(low, w));
					c = wasm_i32x4_add(c, wasm_i32x4_extmul_low_i16x8(high, w));
					d = wasm_i32x4_add(d, wasm_i32x4_extmul_high_i16x8(high, w));
				}
				a = wasm_i16x8_narrow_i32x4(wasm_i32x4_shr(a, 14), wasm_i32x4_shr(b, 14));
				c = wasm_i16x8_narrow_i32x4(wasm_i32x4_shr(c, 14), wasm_i32x4_shr(d, 14));
				wasm_v128_store(&results.scaled[y][x], wasm_u8x16_narrow_i16x8(a, c));
			}
}

static inline v128_t weighted(v128_t r, v128_t g, v128_t b, float fr, float fg, float fb, float offset) {
	v128_t v = wasm_f32x4_add(wasm_f32x4_mul(r, wasm_f32x4_splat(fr)), wasm_f32x4_mul(g, wasm_f32x4_splat(fg)));
	v = wasm_f32x4_add(v, wasm_f32x4_add(wasm_f32x4_mul(b, wasm_f32x4_splat(fb)), wasm_f32x4_splat(offset)));
	return wasm_i32x4_trunc_sat_f32x4(wasm_f32x4_nearest(wasm_f32x4_max(v, wasm_f32x4_splat(0))));
}

static inline void store4(uint8_t *to, v128_t v) {
	v = wasm_i16x8_narrow_i32x4(v, v);
	wasm_v128_store32_lane(to, wasm_u8x16_narrow_i16x8(v, v), 0);
}

// colors makes the brightness and two colour differences of red, green and blue.
EXPORT(colors) void colors(uint32_t rounds) {
	const v128_t byte = wasm_i32x4_splat(255);
	while (rounds--)
		for (int y = 0; y < H; y++)
			for (int x = 0; x < W; x += 4) {
				v128_t v = wasm_v128_load(&picture[y][x * 4]);
				v128_t r = wasm_f32x4_convert_i32x4(wasm_v128_and(v, byte));
				v128_t g = wasm_f32x4_convert_i32x4(wasm_v128_and(wasm_u32x4_shr(v, 8), byte));
				v128_t b = wasm_f32x4_convert_i32x4(wasm_v128_and(wasm_u32x4_shr(v, 16), byte));
				store4(&results.planes[0][y][x], weighted(r, g, b, 0.299f, 0.587f, 0.114f, 0));
				store4(&results.planes[1][y][x], weighted(r, g, b, -0.168736f, -0.331264f, 0.5f, 128));
				store4(&results.planes[2][y][x], weighted(r, g, b, 0.5f, -0.418688f, -0.081312f, 128));
			}
}

static inline v128_t rotate(v128_t a, int32_t ca, v128_t b, int32_t cb) {
	v128_t v = wasm_i32x4_add(wasm_i32x4_mul(a, wasm_i32x4_splat(ca)), wasm_i32x4_mul(b, wasm_i32x4_splat(cb)));
	return wasm_i32x4_shr(wasm_i32x4_add(v, wasm_i32x4_splat(1 << 11)), 12);
}

// A cosine transform of eight values, in each of the four lanes.
static inline void transform8(v128_t *v) {
	v128_t a0 = wasm_i32x4_add(v[0], v[7]), a7 = wasm_i32x4_sub(v[0], v[7]);
	v128_t a1 = wasm_i32x4_add(v[1], v[6]), a6 = wasm_i32x4_sub(v[1], v[6]);
	v128_t a2 = wasm_i32x4_add(v[2], v[5]), a5 = wasm_i32x4_sub(v[2], v[5]);
	v128_t a3 = wasm_i32x4_add(v[3], v[4]), a4 = wasm_i32x4_sub(v[3], v[4]);
	v128_t b0 = wasm_i32x4_add(a0, a3), b3 = wasm_i32x4_sub(a0, a3);
	v128_t b1 = wasm_i32x4_add(a1, a2), b2 = wasm_i32x4_sub(a1, a2);
	v128_t b5 = rotate(a6, 2896, a5, -2896), b6 = rotate(a6, 2896, a5, 2896);
	v128_t c4 = wasm_i32x4_add(a4, b5), c5 = wasm_i32x4_sub(a4, b5);
	v128_t c6 = wasm_i32x4_sub(a7, b6), c7 = wasm_i32x4_add(a7, b6);
	v[0] = rotate(b0, 2896, b1, 2896);
	v[4] = rotate(b0, 2896, b1, -2896);
	v[2] = rotate(b3, 3784, b2, 1567);
	v[6] = rotate(b3, 1567, b2, -3784);
	v[1] = rotate(c7, 4017, c4, 799);
	v[7] = rotate(c7, 799, c4, -4017);
	v[5] = rotate(c6, 2276, c5, 3406);
	v[3] = rotate(c6, 3406, c5, -2276);
}

static inline void transpose4(const v128_t *from, v128_t *to) {
	v128_t a = wasm_i32x4_shuffle(from[0], from[1], 0, 4, 1, 5), b = wasm_i32x4_shuffle(from[0], from[1], 2, 6, 3, 7);
	v128_t c = wasm_i32x4_shuffle(from[2], from[3], 0, 4, 1, 5), d = wasm_i32x4_shuffle(from[2], from[3], 2, 6, 3, 7);
	to[0] = wasm_i64x2_shuffle(a, c, 0, 2);
	to[1] = wasm_i64x2_shuffle(a, c, 1, 3);
	to[2] = wasm_i64x2_shuffle(b, d, 0, 2);
	to[3] = wasm_i64x2_shuffle(b, d, 1, 3);
}

// transform is the cosine transform of blocks of eight by eight.
EXPORT(transform) void transform(uint32_t rounds) {
	while (rounds--)
		for (int block = 0; block < H * W; block += 64) {
			v128_t left[8], right[8], v[16];
			for (int i = 0; i < 8; i++) {
				left[i] = wasm_i32x4_shl(wasm_i32x4_load16x4(&residuals[block + i * 8]), 2);
				right[i] = wasm_i32x4_shl(wasm_i32x4_load16x4(&residuals[block + i * 8 + 4]), 2);
			}
			transform8(left);
			transform8(right);
			transpose4(left, v);
			transpose4(right, v + 4);
			transpose4(left + 4, v + 8);
			transpose4(right + 4, v + 12);
			transform8(v);
			transform8(v + 8);
			for (int i = 0; i < 8; i++) {
				wasm_v128_store(&results.transformed[block + i * 8], wasm_i32x4_shr(v[i], 1));
				wasm_v128_store(&results.transformed[block + i * 8 + 4], wasm_i32x4_shr(v[i + 8], 1));
			}
		}
}

// quantize divides by multiplication, with the signs apart, and adds up the
// places of the last level of each block that is not zero.
EXPORT(quantize) void quantize(uint32_t rounds) {
	const v128_t scale = wasm_i32x4_splat(1311), round = wasm_i32x4_splat(20), least = wasm_i32x4_splat(30);
	while (rounds--)
		for (int block = 0; block < H * W; block += 64) {
			uint32_t last = 0;
			for (int i = 0; i < 64; i += 8) {
				v128_t a = wasm_v128_load(&coefficients[block + i]), b = wasm_v128_load(&coefficients[block + i + 4]);
				v128_t m = wasm_i32x4_abs(a), n = wasm_i32x4_abs(b);
				v128_t keep = wasm_i16x8_narrow_i32x4(wasm_i32x4_gt(m, least), wasm_i32x4_gt(n, least));
				if (!wasm_v128_any_true(keep)) {
					wasm_v128_store(&results.levels[block + i], wasm_i32x4_splat(0));
					continue;
				}
				m = wasm_u32x4_shr(wasm_i32x4_mul(wasm_i32x4_min(wasm_i32x4_add(m, round), wasm_i32x4_splat(1 << 20)), scale), 16);
				n = wasm_u32x4_shr(wasm_i32x4_mul(wasm_i32x4_min(wasm_i32x4_add(n, round), wasm_i32x4_splat(1 << 20)), scale), 16);
				v128_t sa = wasm_i32x4_shr(a, 31), sb = wasm_i32x4_shr(b, 31);
				m = wasm_i32x4_sub(wasm_v128_xor(m, sa), sa);
				n = wasm_i32x4_sub(wasm_v128_xor(n, sb), sb);
				v128_t level = wasm_v128_and(wasm_i16x8_narrow_i32x4(m, n), keep);
				wasm_v128_store(&results.levels[block + i], level);
				last = i + 32 - __builtin_clz(wasm_i16x8_bitmask(keep));
			}
			results.last += last;
		}
}

static __attribute__((noinline)) uint32_t difference(const uint8_t *a, const uint8_t *b) {
	v128_t total = wasm_i32x4_splat(0);
	for (int y = 0; y < 16; y++) {
		v128_t v = wasm_v128_load(a + y * W * 4), w = wasm_v128_load(b + y * W * 4);
		v128_t d = wasm_v128_or(wasm_u8x16_sub_sat(v, w), wasm_u8x16_sub_sat(w, v));
		total = wasm_i32x4_add(total, wasm_u32x4_extadd_pairwise_u16x8(wasm_u16x8_extadd_pairwise_u8x16(d)));
	}
	total = wasm_i32x4_add(total, wasm_i32x4_shuffle(total, total, 2, 3, 0, 1));
	return wasm_i32x4_extract_lane(total, 0) + wasm_i32x4_extract_lane(total, 1);
}

// search finds the places of some blocks of one picture in the other, by the
// sum of the absolute differences.
EXPORT(search) void search(uint32_t rounds) {
	while (rounds--)
		for (int y = 8; y + 24 <= H; y += 16)
			for (int x = 16; x + 32 <= W * 4; x += 64) {
				uint32_t best = ~0u, place = 0;
				for (int dy = -4; dy <= 4; dy += 2)
					for (int dx = -16; dx <= 16; dx += 4) {
						uint32_t d = difference(&picture[y][x], &other[y + dy][x + dx]);
						if (d < best) {
							best = d;
							place = dy * 64 + dx;
						}
					}
				results.places = results.places * 31 + (best ^ place);
			}
}

static inline void interleave(const v128_t *from, v128_t *to) {
	for (int i = 0; i < 4; i++) {
		to[i * 2] = wasm_i16x8_shuffle(from[i], from[i + 4], 0, 8, 1, 9, 2, 10, 3, 11);
		to[i * 2 + 1] = wasm_i16x8_shuffle(from[i], from[i + 4], 4, 12, 5, 13, 6, 14, 7, 15);
	}
}

// hadamard adds up the absolute values of the Hadamard transform of the
// differences between the pictures.
EXPORT(hadamard) void hadamard(uint32_t rounds) {
	while (rounds--)
		for (int y = 0; y < H; y += 8)
			for (int x = 0; x < W * 4; x += 8) {
				v128_t v[8], a[8], b[8];
				for (int i = 0; i < 8; i++)
					v[i] = wasm_i16x8_sub(wasm_u16x8_load8x8(&picture[y + i][x]), wasm_u16x8_load8x8(&other[y + i][x]));
				for (int pass = 0; pass < 2; pass++) {
					for (int step = 4; step; step /= 2)
						for (int i = 0; i < 8; i++)
							if (!(i & step)) {
								v128_t p = v[i], q = v[i + step];
								v[i] = wasm_i16x8_add(p, q);
								v[i + step] = wasm_i16x8_sub(p, q);
							}
					interleave(v, a);
					interleave(a, b);
					interleave(b, v);
				}
				v128_t total = wasm_i32x4_splat(0);
				for (int i = 0; i < 8; i++)
					total = wasm_i32x4_add(total, wasm_i32x4_extadd_pairwise_i16x8(wasm_i16x8_abs(v[i])));
				results.costs += wasm_i32x4_extract_lane(total, 0) + wasm_i32x4_extract_lane(total, 1) +
				                 wasm_i32x4_extract_lane(total, 2) + wasm_i32x4_extract_lane(total, 3);
			}
}

// predict adds to every pixel the one of its three neighbours that is nearest to
// left + above - above left. Each pixel needs the one before it.
EXPORT(predict) void predict(uint32_t rounds) {
	while (rounds--)
		for (int y = 0; y < H; y++) {
			v128_t left = wasm_i16x8_splat(0), corner = left;
			for (int x = 0; x < W * 4; x += 4) {
				v128_t up = wasm_u16x8_extend_low_u8x16(wasm_v128_load32_zero(&results.predicted[y][x]));
				v128_t pa = wasm_i16x8_sub(up, corner), pb = wasm_i16x8_sub(left, corner);
				v128_t pc = wasm_i16x8_abs(wasm_i16x8_add(pa, pb));
				pa = wasm_i16x8_abs(pa);
				pb = wasm_i16x8_abs(pb);
				v128_t least = wasm_i16x8_min(pc, wasm_i16x8_min(pa, pb));
				v128_t near = wasm_v128_bitselect(up, corner, wasm_i16x8_eq(least, pb));
				near = wasm_v128_bitselect(left, near, wasm_i16x8_eq(least, pa));
				v128_t v = wasm_u16x8_extend_low_u8x16(wasm_v128_load32_zero(&picture[y][x]));
				left = wasm_v128_and(wasm_i16x8_add(v, near), wasm_i16x8_splat(255));
				corner = up;
				wasm_v128_store32_lane(&results.predicted[y + 1][x], wasm_u8x16_narrow_i16x8(left, left), 0);
			}
		}
}

// blend puts one picture over the other by its opacity.
EXPORT(blend) void blend(uint32_t rounds) {
	const v128_t full = wasm_i16x8_splat(255), half = wasm_i16x8_splat(128);
	while (rounds--)
		for (int i = 0; i < H * W * 4; i += 16) {
			v128_t over = wasm_v128_load((uint8_t *)picture + i), under = wasm_v128_load((uint8_t *)other + i);
			v128_t opacity = wasm_i8x16_shuffle(over, over, 3, 3, 3, 3, 7, 7, 7, 7, 11, 11, 11, 11, 15, 15, 15, 15);
			v128_t al = wasm_u16x8_extend_low_u8x16(opacity), ah = wasm_u16x8_extend_high_u8x16(opacity);
			v128_t l = wasm_i16x8_add(wasm_i16x8_mul(wasm_u16x8_extend_low_u8x16(over), al),
			                          wasm_i16x8_mul(wasm_u16x8_extend_low_u8x16(under), wasm_i16x8_sub(full, al)));
			v128_t h = wasm_i16x8_add(wasm_i16x8_mul(wasm_u16x8_extend_high_u8x16(over), ah),
			                          wasm_i16x8_mul(wasm_u16x8_extend_high_u8x16(under), wasm_i16x8_sub(full, ah)));
			l = wasm_i16x8_add(l, half);
			h = wasm_i16x8_add(h, half);
			l = wasm_u16x8_shr(wasm_i16x8_add(l, wasm_u16x8_shr(l, 8)), 8);
			h = wasm_u16x8_shr(wasm_i16x8_add(h, wasm_u16x8_shr(h, 8)), 8);
			wasm_v128_store((uint8_t *)results.blended + i, wasm_u8x16_narrow_i16x8(l, h));
		}
}
