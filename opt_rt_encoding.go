// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// optRTEncoding is the `encoding` module: base64 (standard and URL-safe,
// padded, matching Go's encoding/base64 StdEncoding/URLEncoding) and hex
// (lowercase, matching Go's encoding/hex). Decode error messages mirror
// Go's: "illegal base64 data at input byte N" and
// "encoding/hex: invalid byte: U+XXXX" / "encoding/hex: odd length hex
// string", each prefixed with the Vanta function name.
const optRTEncoding = `
// ==== encoding module (opt_rt_encoding.go) ====
static int v_enc_b64_val(unsigned char c, bool url) {
    if (c >= 'A' && c <= 'Z') return c - 'A';
    if (c >= 'a' && c <= 'z') return c - 'a' + 26;
    if (c >= '0' && c <= '9') return c - '0' + 52;
    if (url) {
        if (c == '-') return 62;
        if (c == '_') return 63;
    } else {
        if (c == '+') return 62;
        if (c == '/') return 63;
    }
    return -1;
}
static VStr v_enc_b64_encode(VBytes in, bool url) {
    static const char alpha_std[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    static const char alpha_url[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
    const char* alpha = url ? alpha_url : alpha_std;
    int64_t olen = ((in.n + 2) / 3) * 4;
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)olen + 1);
    int64_t oi = 0;
    for (int64_t i = 0; i < in.n; i += 3) {
        int64_t rem = in.n - i;
        uint32_t v = (uint32_t)in.p[i] << 16;
        if (rem > 1) v |= (uint32_t)in.p[i + 1] << 8;
        if (rem > 2) v |= in.p[i + 2];
        p[oi++] = alpha[(v >> 18) & 63];
        p[oi++] = alpha[(v >> 12) & 63];
        p[oi++] = rem > 1 ? alpha[(v >> 6) & 63] : '=';
        p[oi++] = rem > 2 ? alpha[v & 63] : '=';
    }
    p[olen] = '\0';
    return v_str_lit(p, olen);
}
__attribute__((noinline, cold, noreturn))
static void v_enc_b64_fail(const char* fname, int64_t idx) {
    char* buf = (char*)malloc(160);
    if (!buf) vrt_die("out of memory");
    snprintf(buf, 160, "encoding.%s: illegal base64 data at input byte %lld", fname, (long long)idx);
    vrt_rt_error(buf);
}
// Decodes like Go's StdEncoding/URLEncoding DecodeString: '\r' and '\n'
// are skipped, padding is required, and error offsets are byte indexes
// into the original input.
static VRawBuf v_enc_b64_decode(VStr s, bool url, const char* fname) {
    int64_t cap = s.len + 1;
    unsigned char* kept = (unsigned char*)malloc((size_t)cap);
    int64_t* raw = (int64_t*)malloc((size_t)cap * sizeof(int64_t));
    if (!kept || !raw) vrt_die("out of memory");
    int64_t m = 0;
    for (int64_t i = 0; i < s.len; i++) {
        unsigned char c = (unsigned char)s.data[i];
        if (c == '\r' || c == '\n') continue;
        kept[m] = c;
        raw[m] = i;
        m++;
    }
    VRawBuf out = v_raw_alloc((m / 4) * 3 + 3);
    int64_t oi = 0;
    bool terminal = false;
    for (int64_t q = 0; q < m;) {
        if (terminal) v_enc_b64_fail(fname, raw[q]);
        int64_t rem = m - q;
        if (rem >= 4) {
            int v0 = kept[q] == '=' ? -2 : v_enc_b64_val(kept[q], url);
            if (v0 == -2) v_enc_b64_fail(fname, raw[q]);
            if (v0 < 0) v_enc_b64_fail(fname, raw[q]);
            int v1 = kept[q + 1] == '=' ? -2 : v_enc_b64_val(kept[q + 1], url);
            if (v1 == -2) v_enc_b64_fail(fname, raw[q + 1]);
            if (v1 < 0) v_enc_b64_fail(fname, raw[q + 1]);
            int v2 = kept[q + 2] == '=' ? -2 : v_enc_b64_val(kept[q + 2], url);
            int v3 = kept[q + 3] == '=' ? -2 : v_enc_b64_val(kept[q + 3], url);
            if (v2 == -2 && v3 != -2) v_enc_b64_fail(fname, raw[q + 2]);
            if (v2 < 0 && v2 != -2) v_enc_b64_fail(fname, raw[q + 2]);
            if (v3 < 0 && v3 != -2) v_enc_b64_fail(fname, raw[q + 3]);
            out.data[oi++] = (uint8_t)((v0 << 2) | (v1 >> 4));
            if (v2 != -2) out.data[oi++] = (uint8_t)((v1 << 4) | (v2 >> 2));
            if (v2 != -2 && v3 != -2) out.data[oi++] = (uint8_t)((v2 << 6) | v3);
            if (v2 == -2 || v3 == -2) terminal = true;
            q += 4;
        } else {
            // Final partial quantum at EOF: validate in order, then apply
            // Go's padding rules (error at the first '=' for a truncated
            // pad reports len(input); a truncated data quantum reports
            // the quantum's first byte).
            int64_t eq = -1;
            for (int64_t k = q; k < m; k++) {
                if (kept[k] == '=') { eq = k; break; }
                if (v_enc_b64_val(kept[k], url) < 0) v_enc_b64_fail(fname, raw[k]);
            }
            if (eq >= 0) {
                if (eq - q < 2) v_enc_b64_fail(fname, raw[eq]);
                v_enc_b64_fail(fname, s.len);
            }
            v_enc_b64_fail(fname, raw[q]);
        }
    }
    free(kept);
    free(raw);
    out.len = oi;
    return out;
}
static VStr v_enc_base64_encode(VBytes in) { return v_enc_b64_encode(in, false); }
static VStr v_enc_base64_url_encode(VBytes in) { return v_enc_b64_encode(in, true); }
static VRawBuf v_enc_base64_decode(VStr s) { return v_enc_b64_decode(s, false, "base64_decode"); }
static VRawBuf v_enc_base64_url_decode(VStr s) { return v_enc_b64_decode(s, true, "base64_url_decode"); }
static VStr v_enc_hex_encode(VBytes in) { return v_crypto_hex(in.p, (int)in.n); }
__attribute__((noinline, cold, noreturn))
static void v_enc_hex_fail_byte(unsigned char c) {
    char* buf = (char*)malloc(96);
    if (!buf) vrt_die("out of memory");
    int n = snprintf(buf, 96, "encoding.hex_decode: encoding/hex: invalid byte: U+%04X", c);
    bool printable = (c >= 0x20 && c <= 0x7E) || (c >= 0xA1 && c != 0xAD);
    if (printable) {
        buf[n++] = ' ';
        buf[n++] = '\'';
        if (c == '\'') { buf[n++] = '\\'; buf[n++] = '\''; }
        else if (c == '\\') { buf[n++] = '\\'; buf[n++] = '\\'; }
        else if (c < 0x80) buf[n++] = (char)c;
        else { buf[n++] = (char)(0xC0 | (c >> 6)); buf[n++] = (char)(0x80 | (c & 0x3F)); }
        buf[n++] = '\'';
        buf[n] = '\0';
    }
    vrt_rt_error(buf);
}
static int v_enc_hex_val(unsigned char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    v_enc_hex_fail_byte(c);
    return 0;
}
static VRawBuf v_enc_hex_decode(VStr s) {
    if (s.len % 2 != 0) vrt_rt_error("encoding.hex_decode: encoding/hex: odd length hex string");
    VRawBuf out = v_raw_alloc(s.len / 2);
    for (int64_t i = 0; i < s.len; i += 2) {
        int hi = v_enc_hex_val((unsigned char)s.data[i]);
        int lo = v_enc_hex_val((unsigned char)s.data[i + 1]);
        out.data[i / 2] = (uint8_t)((hi << 4) | lo);
    }
    return out;
}
`
