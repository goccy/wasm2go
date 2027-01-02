// What programs that compute without vectors spend their time in. Each function
// takes the number of times that it repeats its work.
//
// Linked into kernels.wasm: the commands are in kernels.c. Without -msimd128
// clang does not make vectors of the loops.

#include <stdint.h>

#define EXPORT(name) __attribute__((export_name(#name)))
#define LENGTH(array) (sizeof array / sizeof array[0])

// What all of the functions found, for the function sum.
uint32_t answer;

static inline void found(uint32_t v) { answer = answer * 31 + v; }

// found_float finds all bits of v, so the last one counts as well.
static inline void found_float(double v) {
	union {
		double v;
		uint32_t bits[2];
	} u = {v};
	found(u.bits[0]);
	found(u.bits[1]);
}

static inline uint32_t rotate(uint32_t v, int n) { return v >> n | v << (32 - n); }

// random returns the next number of a sequence that goes on from call to call of
// the kernels: with the same numbers in each call, a CPU learns the branches.
static inline uint32_t random(void) {
	static uint32_t v = 1;
	v ^= v << 13;
	v ^= v >> 17;
	return v ^= v << 5;
}

static __attribute__((noinline)) uint32_t fibonacci(uint32_t n) {
	return n < 2 ? n : fibonacci(n - 1) + fibonacci(n - 2);
}

// calls makes many calls of a small function.
EXPORT(calls) void calls(uint32_t rounds) {
	while (rounds--)
		found(fibonacci(19 + rounds % 4));
}

// sha256 hashes 16 KiB: 32-bit integers, most of them in variables.
EXPORT(sha256) void sha256(uint32_t rounds) {
	static const uint32_t k[64] = {
		0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
		0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
		0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
		0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
		0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
		0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
		0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
		0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
	};
	uint32_t h[8] = {0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19};
	for (uint32_t block = 0; block < rounds * 256; block++) {
		uint32_t w[64], s[8];
		for (int i = 0; i < 16; i++)
			w[i] = block * 31 + i;
		for (int i = 16; i < 64; i++) {
			uint32_t a = w[i - 15], b = w[i - 2];
			w[i] = w[i - 16] + (rotate(a, 7) ^ rotate(a, 18) ^ a >> 3) + w[i - 7] + (rotate(b, 17) ^ rotate(b, 19) ^ b >> 10);
		}
		for (int i = 0; i < 8; i++)
			s[i] = h[i];
		for (int i = 0; i < 64; i++) {
			uint32_t t = s[7] + (rotate(s[4], 6) ^ rotate(s[4], 11) ^ rotate(s[4], 25)) + ((s[4] & s[5]) ^ (~s[4] & s[6])) + k[i] + w[i];
			uint32_t u = (rotate(s[0], 2) ^ rotate(s[0], 13) ^ rotate(s[0], 22)) + ((s[0] & s[1]) ^ (s[0] & s[2]) ^ (s[1] & s[2]));
			for (int j = 7; j > 0; j--)
				s[j] = s[j - 1];
			s[4] += t;
			s[0] = t + u;
		}
		for (int i = 0; i < 8; i++)
			h[i] += s[i];
	}
	found(h[0]);
}

// nbody moves five bodies by their gravity: 64-bit floats.
EXPORT(nbody) void nbody(uint32_t rounds) {
	struct {
		double x[3], v[3], mass;
	} bodies[] = {
		{{0, 0, 0}, {0, 0, 0}, 39.47},
		{{4.84, -1.16, -0.1}, {0.6, 2.81, -0.02}, 0.037},
		{{8.34, 4.12, -0.4}, {-1.01, 1.82, 0.008}, 0.011},
		{{12.89, -15.11, -0.22}, {1.08, 0.86, -0.01}, 0.0017},
		{{15.37, -25.9, 0.179}, {0.979, 0.594, -0.034}, 0.002},
	};
	for (uint32_t step = 0; step < rounds * 1000; step++) {
		for (int i = 0; i < LENGTH(bodies); i++)
			for (int j = i + 1; j < LENGTH(bodies); j++) {
				double d[3], square = 0;
				for (int c = 0; c < 3; c++) {
					d[c] = bodies[i].x[c] - bodies[j].x[c];
					square += d[c] * d[c];
				}
				double force = 0.01 / (square * __builtin_sqrt(square));
				for (int c = 0; c < 3; c++) {
					bodies[i].v[c] -= d[c] * bodies[j].mass * force;
					bodies[j].v[c] += d[c] * bodies[i].mass * force;
				}
			}
		for (int i = 0; i < LENGTH(bodies); i++)
			for (int c = 0; c < 3; c++)
				bodies[i].x[c] += 0.01 * bodies[i].v[c];
	}
	for (int i = 0; i < LENGTH(bodies); i++)
		for (int c = 0; c < 3; c++)
			found_float(bodies[i].x[c]);
}

// matmul multiplies two matrices: loops with 64-bit floats in arrays.
EXPORT(matmul) void matmul(uint32_t rounds) {
	enum { N = 50 };
	static double a[N][N], b[N][N], product[N][N];
	while (rounds--) {
		for (int i = 0; i < N; i++)
			for (int j = 0; j < N; j++) {
				a[i][j] = (i * N + j + rounds) % 7 * 0.1;
				b[i][j] = (i * N + j) % 11 * 0.3;
			}
		for (int i = 0; i < N; i++)
			for (int j = 0; j < N; j++) {
				double total = 0;
				for (int k = 0; k < N; k++)
					total += a[i][k] * b[k][j];
				product[i][j] = total;
			}
		for (int i = 0; i < N; i++)
			for (int j = 0; j < N; j++)
				found_float(product[i][j]);
	}
}

// sieve counts prime numbers: single bytes in an array.
EXPORT(sieve) void sieve(uint32_t rounds) {
	static uint8_t composite[1 << 15];
	while (rounds--) {
		__builtin_memset(composite, 0, sizeof composite);
		uint32_t count = 0;
		for (uint32_t i = 2; i < sizeof composite; i++) {
			if (composite[i])
				continue;
			count++;
			for (uint32_t j = i * i; j < sizeof composite; j += i)
				composite[j] = 1;
		}
		found(count);
	}
}

typedef int precedes(uint32_t a, uint32_t b);

static int less(uint32_t a, uint32_t b) { return a < b; }
static int greater(uint32_t a, uint32_t b) { return a > b; }

static __attribute__((noinline)) void quicksort(uint32_t *numbers, int first, int last, precedes *before) {
	while (first < last) {
		uint32_t middle = numbers[first + (last - first) / 2];
		int i = first, j = last;
		while (i <= j) {
			while (before(numbers[i], middle))
				i++;
			while (before(middle, numbers[j]))
				j--;
			if (i <= j) {
				uint32_t v = numbers[i];
				numbers[i++] = numbers[j];
				numbers[j--] = v;
			}
		}
		quicksort(numbers, first, j, before);
		first = i;
	}
}

// sort sorts numbers by a function that it has a pointer to.
EXPORT(sort) void sort(uint32_t rounds) {
	static precedes *const orders[] = {less, greater};
	static uint32_t numbers[1000];
	while (rounds--) {
		for (int i = 0; i < LENGTH(numbers); i++)
			numbers[i] = random();
		quicksort(numbers, 0, LENGTH(numbers) - 1, orders[rounds % 2]);
		for (int i = 0; i < LENGTH(numbers); i++)
			found(numbers[i]);
	}
}

// hashtable counts how often numbers occur: pointers from node to node.
EXPORT(hashtable) void hashtable(uint32_t rounds) {
	static struct node {
		struct node *next;
		uint32_t key, count;
	} nodes[6000], *buckets[1024];
	while (rounds--) {
		struct node *unused = nodes;
		uint32_t total = 0;
		__builtin_memset(buckets, 0, sizeof buckets);
		for (int i = 0; i < LENGTH(nodes); i++) {
			uint32_t key = random() % (LENGTH(nodes) / 2);
			struct node **p = &buckets[key * 2654435761u >> 22];
			while (*p && (*p)->key != key)
				p = &(*p)->next;
			if (!*p) {
				*unused = (struct node){0, key, 0};
				*p = unused++;
			}
			total += ++(*p)->count;
		}
		found(total);
		for (int i = 0; i < LENGTH(buckets); i++)
			found(buckets[i] ? buckets[i]->key : 0);
	}
}

// interpreter runs a program for a machine with three registers: a switch in a
// loop.
EXPORT(interpreter) void interpreter(uint32_t rounds) {
	static const uint8_t code[] = {0, 1, 2, 3, 4, 5, 6, 7, 2, 8, 1, 9, 3, 10, 5, 11, 12};
	uint32_t a = 1, b = 2, c = 3;
	const uint8_t *next = code;
	for (uint32_t left = rounds * 2000; left;)
		switch (*next++) {
		case 0: a += b; break;
		case 1: b ^= c; break;
		case 2: c = c * 5 + 1; break;
		case 3: a -= c; break;
		case 4: b = rotate(b, 29); break;
		case 5: c += a; break;
		case 6: b += a & 1; break;
		case 7: a ^= b >> 2; break;
		case 8: c -= b; break;
		case 9: a *= 3; break;
		case 10: b += 7; break;
		case 11: c ^= a; break;
		default:
			next = code;
			left--;
		}
	found(a ^ b ^ c);
}

static uint32_t length(const char *s) {
	uint32_t n = 0;
	while (s[n])
		n++;
	return n;
}

static char *copy(char *to, const char *from) {
	while ((*to = *from++))
		to++;
	return to;
}

static int compare(const char *a, const char *b) {
	while (*a && *a == *b)
		a++, b++;
	return *a - *b;
}

// strings joins, splits and compares words.
EXPORT(strings) void strings(uint32_t rounds) {
	uint32_t total = 0;
	for (uint32_t i = 0; i < rounds * 400; i++) {
		char word[32], joined[64];
		uint32_t n = 4 + random() % 24;
		for (uint32_t j = 0; j < n; j++)
			word[j] = 'a' + random() % 26;
		word[n] = 0;
		copy(copy(copy(joined, word), "/"), word);
		total += length(joined);
		char *slash = joined;
		while (*slash != '/')
			slash++;
		*slash = 0;
		slash[1 + random() % n] ^= 1;
		total = total * 31 + compare(joined, slash + 1);
		total += compare(joined, "north") < 0;
	}
	found(total);
}

// mix64 computes with 64-bit integers.
EXPORT(mix64) void mix64(uint32_t rounds) {
	uint64_t x = 88172645463325252, mixed = 0;
	for (uint32_t i = 0; i < rounds * 30000; i++) {
		x ^= x << 13;
		x ^= x >> 7;
		x ^= x << 17;
		mixed = (mixed ^ x) * 0x9e3779b97f4a7c15;
		mixed = mixed << 31 | mixed >> 33;
	}
	found(mixed ^ mixed >> 32);
}
