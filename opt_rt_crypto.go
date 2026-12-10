// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// optRTCrypto is the `crypto` module: MD5, SHA-1, SHA-256, HMAC-SHA256 (hex
// digests, as crypto/* + encoding/hex produce) and OS-entropy random bytes.
const optRTCrypto = `
// ==== crypto module (opt_rt_crypto.go) ====
typedef struct { uint32_t h[8]; uint64_t n; uint8_t buf[64]; int nb; } VSha256;
static const uint32_t v_sha256_k[64] = {
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
};
static inline uint32_t v_ror32(uint32_t x, int n) { return (x >> n) | (x << (32 - n)); }
static inline uint32_t v_rol32(uint32_t x, int n) { return (x << n) | (x >> (32 - n)); }
static void v_sha256_block(VSha256* c, const uint8_t* p) {
    uint32_t w[64];
    for (int i = 0; i < 16; i++) w[i] = (uint32_t)p[4*i] << 24 | (uint32_t)p[4*i+1] << 16 | (uint32_t)p[4*i+2] << 8 | p[4*i+3];
    for (int i = 16; i < 64; i++) {
        uint32_t s0 = v_ror32(w[i-15], 7) ^ v_ror32(w[i-15], 18) ^ (w[i-15] >> 3);
        uint32_t s1 = v_ror32(w[i-2], 17) ^ v_ror32(w[i-2], 19) ^ (w[i-2] >> 10);
        w[i] = w[i-16] + s0 + w[i-7] + s1;
    }
    uint32_t a = c->h[0], b = c->h[1], cc = c->h[2], d = c->h[3], e = c->h[4], f = c->h[5], g = c->h[6], h = c->h[7];
    for (int i = 0; i < 64; i++) {
        uint32_t S1 = v_ror32(e, 6) ^ v_ror32(e, 11) ^ v_ror32(e, 25);
        uint32_t ch = (e & f) ^ (~e & g);
        uint32_t t1 = h + S1 + ch + v_sha256_k[i] + w[i];
        uint32_t S0 = v_ror32(a, 2) ^ v_ror32(a, 13) ^ v_ror32(a, 22);
        uint32_t mj = (a & b) ^ (a & cc) ^ (b & cc);
        uint32_t t2 = S0 + mj;
        h = g; g = f; f = e; e = d + t1; d = cc; cc = b; b = a; a = t1 + t2;
    }
    c->h[0] += a; c->h[1] += b; c->h[2] += cc; c->h[3] += d; c->h[4] += e; c->h[5] += f; c->h[6] += g; c->h[7] += h;
}
static void v_sha256_init(VSha256* c) {
    static const uint32_t iv[8] = {0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19};
    memcpy(c->h, iv, sizeof iv); c->n = 0; c->nb = 0;
}
static void v_sha256_update(VSha256* c, const uint8_t* p, int64_t n) {
    c->n += (uint64_t)n;
    while (n > 0) {
        if (c->nb == 0 && n >= 64) { v_sha256_block(c, p); p += 64; n -= 64; continue; }
        int take = 64 - c->nb;
        if (take > n) take = (int)n;
        memcpy(c->buf + c->nb, p, (size_t)take);
        c->nb += take; p += take; n -= take;
        if (c->nb == 64) { v_sha256_block(c, c->buf); c->nb = 0; }
    }
}
static void v_sha256_final(VSha256* c, uint8_t out[32]) {
    uint64_t bits = c->n * 8u;
    uint8_t pad = 0x80;
    v_sha256_update(c, &pad, 1);
    uint8_t z = 0;
    while (c->nb != 56) v_sha256_update(c, &z, 1);
    uint8_t lb[8];
    for (int i = 0; i < 8; i++) lb[i] = (uint8_t)(bits >> (56 - 8 * i));
    v_sha256_update(c, lb, 8);
    for (int i = 0; i < 8; i++) { out[4*i] = (uint8_t)(c->h[i] >> 24); out[4*i+1] = (uint8_t)(c->h[i] >> 16); out[4*i+2] = (uint8_t)(c->h[i] >> 8); out[4*i+3] = (uint8_t)c->h[i]; }
}
typedef struct { uint32_t h[5]; uint64_t n; uint8_t buf[64]; int nb; } VSha1;
static void v_sha1_block(VSha1* c, const uint8_t* p) {
    uint32_t w[80];
    for (int i = 0; i < 16; i++) w[i] = (uint32_t)p[4*i] << 24 | (uint32_t)p[4*i+1] << 16 | (uint32_t)p[4*i+2] << 8 | p[4*i+3];
    for (int i = 16; i < 80; i++) w[i] = v_rol32(w[i-3] ^ w[i-8] ^ w[i-14] ^ w[i-16], 1);
    uint32_t a = c->h[0], b = c->h[1], cc = c->h[2], d = c->h[3], e = c->h[4];
    for (int i = 0; i < 80; i++) {
        uint32_t f, k;
        if (i < 20) { f = (b & cc) | (~b & d); k = 0x5A827999; }
        else if (i < 40) { f = b ^ cc ^ d; k = 0x6ED9EBA1; }
        else if (i < 60) { f = (b & cc) | (b & d) | (cc & d); k = 0x8F1BBCDC; }
        else { f = b ^ cc ^ d; k = 0xCA62C1D6; }
        uint32_t t = v_rol32(a, 5) + f + e + k + w[i];
        e = d; d = cc; cc = v_rol32(b, 30); b = a; a = t;
    }
    c->h[0] += a; c->h[1] += b; c->h[2] += cc; c->h[3] += d; c->h[4] += e;
}
static void v_sha1_sum(const uint8_t* p, int64_t n, uint8_t out[20]) {
    VSha1 c = {{0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476, 0xC3D2E1F0}, 0, {0}, 0};
    uint64_t bits = (uint64_t)n * 8u;
    int64_t i = 0;
    for (; i + 64 <= n; i += 64) v_sha1_block(&c, p + i);
    uint8_t tail[128];
    int64_t rem = n - i;
    memcpy(tail, p + i, (size_t)rem);
    tail[rem] = 0x80;
    int64_t tl = rem + 1 + 8 <= 64 ? 64 : 128;
    memset(tail + rem + 1, 0, (size_t)(tl - rem - 1));
    for (int k = 0; k < 8; k++) tail[tl - 1 - k] = (uint8_t)(bits >> (8 * k));
    v_sha1_block(&c, tail);
    if (tl == 128) v_sha1_block(&c, tail + 64);
    for (int k = 0; k < 5; k++) { out[4*k] = (uint8_t)(c.h[k] >> 24); out[4*k+1] = (uint8_t)(c.h[k] >> 16); out[4*k+2] = (uint8_t)(c.h[k] >> 8); out[4*k+3] = (uint8_t)c.h[k]; }
}
static void v_md5_block(uint32_t h[4], const uint8_t* p) {
    static const uint32_t K[64] = {
        0xd76aa478, 0xe8c7b756, 0x242070db, 0xc1bdceee, 0xf57c0faf, 0x4787c62a, 0xa8304613, 0xfd469501,
        0x698098d8, 0x8b44f7af, 0xffff5bb1, 0x895cd7be, 0x6b901122, 0xfd987193, 0xa679438e, 0x49b40821,
        0xf61e2562, 0xc040b340, 0x265e5a51, 0xe9b6c7aa, 0xd62f105d, 0x02441453, 0xd8a1e681, 0xe7d3fbc8,
        0x21e1cde6, 0xc33707d6, 0xf4d50d87, 0x455a14ed, 0xa9e3e905, 0xfcefa3f8, 0x676f02d9, 0x8d2a4c8a,
        0xfffa3942, 0x8771f681, 0x6d9d6122, 0xfde5380c, 0xa4beea44, 0x4bdecfa9, 0xf6bb4b60, 0xbebfbc70,
        0x289b7ec6, 0xeaa127fa, 0xd4ef3085, 0x04881d05, 0xd9d4d039, 0xe6db99e5, 0x1fa27cf8, 0xc4ac5665,
        0xf4292244, 0x432aff97, 0xab9423a7, 0xfc93a039, 0x655b59c3, 0x8f0ccc92, 0xffeff47d, 0x85845dd1,
        0x6fa87e4f, 0xfe2ce6e0, 0xa3014314, 0x4e0811a1, 0xf7537e82, 0xbd3af235, 0x2ad7d2bb, 0xeb86d391
    };
    static const int S[64] = {
        7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22,
        5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20,
        4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23,
        6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21
    };
    uint32_t m[16];
    for (int i = 0; i < 16; i++) m[i] = (uint32_t)p[4*i] | (uint32_t)p[4*i+1] << 8 | (uint32_t)p[4*i+2] << 16 | (uint32_t)p[4*i+3] << 24;
    uint32_t a = h[0], b = h[1], c = h[2], d = h[3];
    for (int i = 0; i < 64; i++) {
        uint32_t f;
        int g;
        if (i < 16) { f = (b & c) | (~b & d); g = i; }
        else if (i < 32) { f = (d & b) | (~d & c); g = (5 * i + 1) % 16; }
        else if (i < 48) { f = b ^ c ^ d; g = (3 * i + 5) % 16; }
        else { f = c ^ (b | ~d); g = (7 * i) % 16; }
        uint32_t t = d;
        d = c;
        c = b;
        b = b + v_rol32(a + f + K[i] + m[g], S[i]);
        a = t;
    }
    h[0] += a; h[1] += b; h[2] += c; h[3] += d;
}
static void v_md5_sum(const uint8_t* p, int64_t n, uint8_t out[16]) {
    uint32_t h[4] = {0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476};
    uint64_t bits = (uint64_t)n * 8u;
    int64_t i = 0;
    for (; i + 64 <= n; i += 64) v_md5_block(h, p + i);
    uint8_t tail[128];
    int64_t rem = n - i;
    memcpy(tail, p + i, (size_t)rem);
    tail[rem] = 0x80;
    int64_t tl = rem + 1 + 8 <= 64 ? 64 : 128;
    memset(tail + rem + 1, 0, (size_t)(tl - rem - 1));
    for (int k = 0; k < 8; k++) tail[tl - 8 + k] = (uint8_t)(bits >> (8 * k));
    v_md5_block(h, tail);
    if (tl == 128) v_md5_block(h, tail + 64);
    for (int k = 0; k < 4; k++) { out[4*k] = (uint8_t)h[k]; out[4*k+1] = (uint8_t)(h[k] >> 8); out[4*k+2] = (uint8_t)(h[k] >> 16); out[4*k+3] = (uint8_t)(h[k] >> 24); }
}
static VStr v_crypto_hex(const uint8_t* d, int n) {
    static const char hx[] = "0123456789abcdef";
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)n * 2 + 1);
    for (int i = 0; i < n; i++) { p[2*i] = hx[d[i] >> 4]; p[2*i+1] = hx[d[i] & 0xF]; }
    p[2*n] = '\0';
    return v_str_lit(p, 2 * n);
}
// A hash input: the bytes of a string, a raw buffer, or a u8 array.
typedef struct { const uint8_t* p; int64_t n; } VBytes;
static inline VBytes v_bytes_str(VStr s) { VBytes b = {(const uint8_t*)s.data, s.len}; return b; }
static inline VBytes v_bytes_raw(VRawBuf r) { v_check_raw_arena(r); VBytes b = {r.data, r.len}; return b; }
static inline VBytes v_bytes_u8(VVec_u8 v) { VBytes b = {v.data, v.len}; return b; }
static VStr v_crypto_sha256_hex(VBytes in) {
    VSha256 c; v_sha256_init(&c); v_sha256_update(&c, in.p, in.n);
    uint8_t d[32]; v_sha256_final(&c, d);
    return v_crypto_hex(d, 32);
}
static VStr v_crypto_sha1_hex(VBytes in) { uint8_t d[20]; v_sha1_sum(in.p, in.n, d); return v_crypto_hex(d, 20); }
static VStr v_crypto_md5_hex(VBytes in) { uint8_t d[16]; v_md5_sum(in.p, in.n, d); return v_crypto_hex(d, 16); }
static VStr v_crypto_hmac_sha256_hex(VBytes key, VBytes msg) {
    uint8_t k[64];
    memset(k, 0, sizeof k);
    if (key.n > 64) {
        VSha256 c; v_sha256_init(&c); v_sha256_update(&c, key.p, key.n); v_sha256_final(&c, k);
    } else if (key.n > 0) {
        memcpy(k, key.p, (size_t)key.n);
    }
    uint8_t ipad[64], opad[64];
    for (int i = 0; i < 64; i++) { ipad[i] = k[i] ^ 0x36; opad[i] = k[i] ^ 0x5c; }
    VSha256 c;
    uint8_t inner[32], out[32];
    v_sha256_init(&c); v_sha256_update(&c, ipad, 64); v_sha256_update(&c, msg.p, msg.n); v_sha256_final(&c, inner);
    v_sha256_init(&c); v_sha256_update(&c, opad, 64); v_sha256_update(&c, inner, 32); v_sha256_final(&c, out);
    return v_crypto_hex(out, 32);
}
static VRawBuf v_crypto_random_bytes(int64_t n) {
    if (n < 0) vrt_rt_error("random_bytes: negative size");
    VRawBuf b = v_raw_alloc(n);
#if defined(__APPLE__) || defined(__FreeBSD__) || defined(__OpenBSD__) || defined(__NetBSD__)
    if (n > 0) arc4random_buf(b.data, (size_t)n);
#else
    if (n > 0) {
        FILE* f = fopen("/dev/urandom", "rb");
        if (!f || fread(b.data, 1, (size_t)n, f) != (size_t)n) vrt_rt_error("random_bytes: entropy source unavailable");
        fclose(f);
    }
#endif
    return b;
}
`
