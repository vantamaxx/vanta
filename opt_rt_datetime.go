// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// C runtime for the --opt `datetime` module.
//
// The interpreter turns a strftime-style format into a Go reference layout
// (%Y -> 2006, %m -> 01, ...) and hands it to time.Format / time.ParseInLocation,
// so every other character of the format is interpreted as a Go layout element
// too. This file is a faithful C port of Go's time/format.go (nextStdChunk,
// appendFormat, parse and its error messages); zone data comes from the C
// library's localtime_r, which reads the same TZ / zoneinfo sources as Go.
//
// A VDateTime is an instant (Unix seconds + nanoseconds) plus its location:
// Local, UTC, or a fixed zone (offset + abbreviation) produced by parsing.

const optRTDatetime = `
// ==== datetime module (opt_rt_datetime.go) ====
enum { VDT_LOCAL = 0, VDT_UTC = 1, VDT_FIXED = 2 };
typedef struct { int64_t sec; int64_t nsec; int32_t loc; int32_t off; VStr zone; } VDateTime;

static int64_t vdt_fdiv(int64_t a, int64_t b) { int64_t q = a / b; if ((a % b != 0) && ((a < 0) != (b < 0))) q--; return q; }
static int64_t vdt_days_from_civil(int64_t y, int64_t m, int64_t d) {
    y -= m <= 2;
    int64_t era = (y >= 0 ? y : y - 399) / 400;
    int64_t yoe = y - era * 400;
    int64_t doy = (153 * (m > 2 ? m - 3 : m + 9) + 2) / 5 + d - 1;
    int64_t doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return era * 146097 + doe - 719468;
}
static void vdt_civil(int64_t z, int64_t* y, int64_t* m, int64_t* d) {
    z += 719468;
    int64_t era = (z >= 0 ? z : z - 146096) / 146097;
    int64_t doe = z - era * 146097;
    int64_t yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    int64_t doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    int64_t mp = (5 * doy + 2) / 153;
    *d = doy - (153 * mp + 2) / 5 + 1;
    *m = mp < 10 ? mp + 3 : mp - 9;
    *y = yoe + era * 400 + (*m <= 2);
}
static bool vdt_is_leap(int64_t y) { return y % 4 == 0 && (y % 100 != 0 || y % 400 == 0); }
static int64_t vdt_days_in(int64_t m, int64_t y) {
    static const int dm[12] = {31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31};
    if (m == 2 && vdt_is_leap(y)) return 29;
    return dm[m - 1];
}
static int64_t vdt_days_before(int64_t m) {
    static const int db[13] = {0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334, 365};
    return db[m - 1];
}

// Local zone (TZ / zoneinfo via the C library): offset east of UTC and abbreviation.
static void vdt_local_zone(int64_t sec, int32_t* off, VStr* name) {
    static bool inited = false;
    if (!inited) { tzset(); inited = true; }
    time_t t = (time_t)sec;
    struct tm tm;
    if (!localtime_r(&t, &tm)) { *off = 0; if (name) *name = vdm_cstr("UTC"); return; }
    int64_t local = vdt_days_from_civil((int64_t)tm.tm_year + 1900, tm.tm_mon + 1, tm.tm_mday) * 86400
        + tm.tm_hour * 3600 + tm.tm_min * 60 + tm.tm_sec;
    *off = (int32_t)(local - sec);
    if (name) {
        char zb[64];
        size_t zn = strftime(zb, sizeof zb, "%Z", &tm);
        *name = vdm_copy(zb, (int64_t)zn);
    }
}
static void vdt_zone(VDateTime t, int32_t* off, VStr* name) {
    if (t.loc == VDT_UTC) { *off = 0; if (name) *name = vdm_cstr("UTC"); return; }
    if (t.loc == VDT_FIXED) { *off = t.off; if (name) *name = t.zone; return; }
    vdt_local_zone(t.sec, off, name);
}
// Calendar fields of t in its own location.
typedef struct { int64_t year, month, day, yday, hour, min, sec, wday; } VDTFields;
static VDTFields vdt_fields(VDateTime t) {
    int32_t off;
    vdt_zone(t, &off, NULL);
    int64_t abs = t.sec + off;
    int64_t days = vdt_fdiv(abs, 86400);
    int64_t sod = abs - days * 86400;
    VDTFields f;
    vdt_civil(days, &f.year, &f.month, &f.day);
    f.yday = days - vdt_days_from_civil(f.year, 1, 1) + 1;
    f.hour = sod / 3600;
    f.min = sod % 3600 / 60;
    f.sec = sod % 60;
    f.wday = ((days % 7) + 7 + 4) % 7;
    return f;
}
static inline VDateTime vdt_make(int64_t sec, int64_t nsec, int32_t loc, int32_t off, VStr zone) {
    VDateTime t;
    t.sec = sec; t.nsec = nsec; t.loc = loc; t.off = off; t.zone = zone;
    return t;
}
// Go time.Date: normalizes overflowing fields, then resolves the zone offset.
static void vdt_norm(int64_t* hi, int64_t* lo, int64_t base) {
    if (*lo < 0) { int64_t n = (-*lo - 1) / base + 1; *hi -= n; *lo += n * base; }
    if (*lo >= base) { int64_t n = *lo / base; *hi += n; *lo -= n * base; }
}
static VDateTime vdt_date(int64_t year, int64_t month, int64_t day, int64_t hour, int64_t min, int64_t sec, int64_t nsec,
                          int32_t loc, int32_t off, VStr zone) {
    int64_t m = month - 1;
    vdt_norm(&year, &m, 12);
    month = m + 1;
    vdt_norm(&sec, &nsec, 1000000000);
    vdt_norm(&min, &sec, 60);
    vdt_norm(&hour, &min, 60);
    vdt_norm(&day, &hour, 24);
    int64_t days = vdt_days_from_civil(year, month, 1) + day - 1;
    int64_t unix = days * 86400 + hour * 3600 + min * 60 + sec;
    if (loc == VDT_LOCAL) {
        int32_t o1;
        vdt_local_zone(unix, &o1, NULL);
        if (o1 != 0) {
            int32_t o2;
            vdt_local_zone(unix - o1, &o2, NULL);
            unix -= o2;
        }
    } else if (loc == VDT_FIXED) {
        unix -= off;
    }
    return vdt_make(unix, nsec, loc, off, zone);
}
static VDateTime v_dt_now(void) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    return vdt_make((int64_t)ts.tv_sec, (int64_t)ts.tv_nsec, VDT_LOCAL, 0, v_str_lit("", 0));
}
// Go's float64 -> int64 conversion as performed on arm64 (saturating, NaN -> 0).
static inline int64_t vdt_f2i(double f) {
    if (f != f) return 0;
    if (f >= 9223372036854775807.0) return INT64_MAX;
    if (f <= -9223372036854775808.0) return INT64_MIN;
    return (int64_t)f;
}
static VDateTime v_dt_from_timestamp(double f) {
    int64_t sec = vdt_f2i(f);
    int64_t nsec = vdt_f2i((f - (double)sec) * 1e9);
    if (nsec < 0 || nsec >= 1000000000) {
        int64_t n = nsec / 1000000000;
        sec += n;
        nsec -= n * 1000000000;
        if (nsec < 0) { nsec += 1000000000; sec--; }
    }
    return vdt_make(sec, nsec, VDT_LOCAL, 0, v_str_lit("", 0));
}
static inline double v_dt_timestamp(VDateTime t) {
    int64_t ns = (int64_t)((uint64_t)t.sec * 1000000000u + (uint64_t)t.nsec);
    return (double)ns / 1e9;
}
static inline int64_t v_dt_weekday(VDateTime t) { return vdt_fields(t).wday; }
static inline int64_t v_dt_year(VDateTime t) { return vdt_fields(t).year; }
static inline int64_t v_dt_month(VDateTime t) { return vdt_fields(t).month; }
static inline int64_t v_dt_day(VDateTime t) { return vdt_fields(t).day; }
static inline int64_t v_dt_hour(VDateTime t) { return vdt_fields(t).hour; }
static inline int64_t v_dt_minute(VDateTime t) { return vdt_fields(t).min; }
static inline int64_t v_dt_second(VDateTime t) { return vdt_fields(t).sec; }
static VDateTime v_dt_add_ns(VDateTime t, double dns) {
    int64_t d = vdt_f2i(dns);
    int64_t dsec = d / 1000000000;
    int64_t nsec = t.nsec + d % 1000000000;
    if (nsec >= 1000000000) { dsec++; nsec -= 1000000000; }
    else if (nsec < 0) { dsec--; nsec += 1000000000; }
    t.sec += dsec;
    t.nsec = nsec;
    return t;
}
static VDateTime v_dt_add_seconds(VDateTime t, double f) { return v_dt_add_ns(t, f * 1e9); }
static VDateTime v_dt_add_minutes(VDateTime t, double f) { return v_dt_add_ns(t, f * 6e10); }
static VDateTime v_dt_add_hours(VDateTime t, double f) { return v_dt_add_ns(t, f * 3.6e12); }
static inline double v_dt_diff_seconds(VDateTime a, VDateTime b) {
    return (double)(a.sec - b.sec) + (double)(a.nsec - b.nsec) / 1e9;
}
static VDateTime v_dt_add_days(VDateTime t, int64_t n) {
    VDTFields f = vdt_fields(t);
    return vdt_date(f.year, f.month, f.day + n, f.hour, f.min, f.sec, t.nsec, t.loc, t.off, t.zone);
}
static inline bool v_dt_eq(VDateTime a, VDateTime b) { return a.sec == b.sec && a.nsec == b.nsec; }

// ---- Go layout elements (time.nextStdChunk) ----
enum {
    VDS_None = 0, VDS_LongMonth, VDS_Month, VDS_NumMonth, VDS_ZeroMonth, VDS_LongWeekDay, VDS_WeekDay,
    VDS_Day, VDS_UnderDay, VDS_ZeroDay, VDS_UnderYearDay, VDS_ZeroYearDay, VDS_Hour, VDS_Hour12, VDS_ZeroHour12,
    VDS_Minute, VDS_ZeroMinute, VDS_Second, VDS_ZeroSecond, VDS_LongYear, VDS_Year, VDS_PM, VDS_pm, VDS_TZ,
    VDS_ISO8601TZ, VDS_ISO8601SecondsTZ, VDS_ISO8601ShortTZ, VDS_ISO8601ColonTZ, VDS_ISO8601ColonSecondsTZ,
    VDS_NumTZ, VDS_NumSecondsTz, VDS_NumShortTZ, VDS_NumColonTZ, VDS_NumColonSecondsTZ, VDS_Frac0, VDS_Frac9
};
typedef struct { int64_t pre; int std; int64_t suf; int ndig; char sep; } VDSChunk;
static inline bool vdt_isdig(const char* s, int64_t n, int64_t i) { return i < n && s[i] >= '0' && s[i] <= '9'; }
static inline bool vdt_has(const char* l, int64_t n, int64_t i, const char* w) {
    int64_t k = (int64_t)strlen(w);
    return n >= i + k && memcmp(l + i, w, (size_t)k) == 0;
}
static VDSChunk vdt_next_std(const char* l, int64_t n) {
    VDSChunk c = {n, VDS_None, n, 0, '.'};
#define VDS_RET(PRE, STD, SUF) do { c.pre = (PRE); c.std = (STD); c.suf = (SUF); return c; } while (0)
    for (int64_t i = 0; i < n; i++) {
        switch (l[i]) {
        case 'J':
            if (vdt_has(l, n, i, "Jan")) {
                if (vdt_has(l, n, i, "January")) VDS_RET(i, VDS_LongMonth, i + 7);
                if (!(i + 3 < n && l[i + 3] >= 'a' && l[i + 3] <= 'z')) VDS_RET(i, VDS_Month, i + 3);
            }
            break;
        case 'M':
            if (n >= i + 3) {
                if (vdt_has(l, n, i, "Mon")) {
                    if (vdt_has(l, n, i, "Monday")) VDS_RET(i, VDS_LongWeekDay, i + 6);
                    if (!(i + 3 < n && l[i + 3] >= 'a' && l[i + 3] <= 'z')) VDS_RET(i, VDS_WeekDay, i + 3);
                }
                if (vdt_has(l, n, i, "MST")) VDS_RET(i, VDS_TZ, i + 3);
            }
            break;
        case '0':
            if (n >= i + 2 && l[i + 1] >= '1' && l[i + 1] <= '6') {
                static const int std0x[6] = {VDS_ZeroMonth, VDS_ZeroDay, VDS_ZeroHour12, VDS_ZeroMinute, VDS_ZeroSecond, VDS_Year};
                VDS_RET(i, std0x[l[i + 1] - '1'], i + 2);
            }
            if (n >= i + 3 && l[i + 1] == '0' && l[i + 2] == '2') VDS_RET(i, VDS_ZeroYearDay, i + 3);
            break;
        case '1':
            if (n >= i + 2 && l[i + 1] == '5') VDS_RET(i, VDS_Hour, i + 2);
            VDS_RET(i, VDS_NumMonth, i + 1);
        case '2':
            if (vdt_has(l, n, i, "2006")) VDS_RET(i, VDS_LongYear, i + 4);
            VDS_RET(i, VDS_Day, i + 1);
        case '_':
            if (n >= i + 2 && l[i + 1] == '2') {
                if (n >= i + 5 && memcmp(l + i + 1, "2006", 4) == 0) VDS_RET(i + 1, VDS_LongYear, i + 5);
                VDS_RET(i, VDS_UnderDay, i + 2);
            }
            if (n >= i + 3 && l[i + 1] == '_' && l[i + 2] == '2') VDS_RET(i, VDS_UnderYearDay, i + 3);
            break;
        case '3': VDS_RET(i, VDS_Hour12, i + 1);
        case '4': VDS_RET(i, VDS_Minute, i + 1);
        case '5': VDS_RET(i, VDS_Second, i + 1);
        case 'P':
            if (n >= i + 2 && l[i + 1] == 'M') VDS_RET(i, VDS_PM, i + 2);
            break;
        case 'p':
            if (n >= i + 2 && l[i + 1] == 'm') VDS_RET(i, VDS_pm, i + 2);
            break;
        case '-':
            if (vdt_has(l, n, i, "-070000")) VDS_RET(i, VDS_NumSecondsTz, i + 7);
            if (vdt_has(l, n, i, "-07:00:00")) VDS_RET(i, VDS_NumColonSecondsTZ, i + 9);
            if (vdt_has(l, n, i, "-0700")) VDS_RET(i, VDS_NumTZ, i + 5);
            if (vdt_has(l, n, i, "-07:00")) VDS_RET(i, VDS_NumColonTZ, i + 6);
            if (vdt_has(l, n, i, "-07")) VDS_RET(i, VDS_NumShortTZ, i + 3);
            break;
        case 'Z':
            if (vdt_has(l, n, i, "Z070000")) VDS_RET(i, VDS_ISO8601SecondsTZ, i + 7);
            if (vdt_has(l, n, i, "Z07:00:00")) VDS_RET(i, VDS_ISO8601ColonSecondsTZ, i + 9);
            if (vdt_has(l, n, i, "Z0700")) VDS_RET(i, VDS_ISO8601TZ, i + 5);
            if (vdt_has(l, n, i, "Z07:00")) VDS_RET(i, VDS_ISO8601ColonTZ, i + 6);
            if (vdt_has(l, n, i, "Z07")) VDS_RET(i, VDS_ISO8601ShortTZ, i + 3);
            break;
        case '.': case ',':
            if (i + 1 < n && (l[i + 1] == '0' || l[i + 1] == '9')) {
                char ch = l[i + 1];
                int64_t j = i + 1;
                while (j < n && l[j] == ch) j++;
                if (!vdt_isdig(l, n, j)) {
                    c.ndig = (int)((j - (i + 1)) & 0xfff);
                    c.sep = l[i];
                    VDS_RET(i, ch == '9' ? VDS_Frac9 : VDS_Frac0, j);
                }
            }
            break;
        }
    }
#undef VDS_RET
    return c;
}
static const char* const vdt_long_days[7] = {"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"};
static const char* const vdt_short_days[7] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
static const char* const vdt_short_months[12] = {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"};
static const char* const vdt_long_months[12] = {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"};
// time.appendInt
static void vdt_append_int(VSb* b, int64_t x, int width) {
    uint64_t u = (uint64_t)x;
    if (x < 0) { vsb_putc(b, '-'); u = 0u - (uint64_t)x; }
    char t[24];
    int n = 0;
    do { t[n++] = (char)('0' + u % 10u); u /= 10u; } while (u > 0);
    for (int pad = width - n; pad > 0; pad--) vsb_putc(b, '0');
    while (n > 0) vsb_putc(b, t[--n]);
}
static void vdt_append_nano(VSb* b, int64_t ns, int std, int ndig, char sep) {
    bool trim = std == VDS_Frac9;
    if (trim && (ndig == 0 || ns == 0)) return;
    vsb_putc(b, sep);
    vdt_append_int(b, ns, 9);
    if (ndig < 9) b->len -= 9 - ndig;
    if (trim) {
        while (b->len > 0 && b->p[b->len - 1] == '0') b->len--;
        if (b->len > 0 && b->p[b->len - 1] == sep) b->len--;
    }
}
// time.Time.AppendFormat
static void vdt_format_to(VSb* b, VDateTime t, const char* layout, int64_t ln) {
    int32_t off;
    VStr name;
    vdt_zone(t, &off, &name);
    VDTFields f = vdt_fields(t);
    while (ln > 0) {
        VDSChunk c = vdt_next_std(layout, ln);
        vsb_put(b, layout, c.pre);
        if (c.std == VDS_None) break;
        layout += c.suf;
        ln -= c.suf;
        switch (c.std) {
        case VDS_Year: { int64_t y = f.year < 0 ? -f.year : f.year; vdt_append_int(b, y % 100, 2); break; }
        case VDS_LongYear: vdt_append_int(b, f.year, 4); break;
        case VDS_Month: vsb_cstr(b, vdt_short_months[f.month - 1]); break;
        case VDS_LongMonth: vsb_cstr(b, vdt_long_months[f.month - 1]); break;
        case VDS_NumMonth: vdt_append_int(b, f.month, 0); break;
        case VDS_ZeroMonth: vdt_append_int(b, f.month, 2); break;
        case VDS_WeekDay: vsb_cstr(b, vdt_short_days[f.wday]); break;
        case VDS_LongWeekDay: vsb_cstr(b, vdt_long_days[f.wday]); break;
        case VDS_Day: vdt_append_int(b, f.day, 0); break;
        case VDS_UnderDay: if (f.day < 10) vsb_putc(b, ' '); vdt_append_int(b, f.day, 0); break;
        case VDS_ZeroDay: vdt_append_int(b, f.day, 2); break;
        case VDS_UnderYearDay:
            if (f.yday < 100) { vsb_putc(b, ' '); if (f.yday < 10) vsb_putc(b, ' '); }
            vdt_append_int(b, f.yday, 0);
            break;
        case VDS_ZeroYearDay: vdt_append_int(b, f.yday, 3); break;
        case VDS_Hour: vdt_append_int(b, f.hour, 2); break;
        case VDS_Hour12: { int64_t h = f.hour % 12; if (h == 0) h = 12; vdt_append_int(b, h, 0); break; }
        case VDS_ZeroHour12: { int64_t h = f.hour % 12; if (h == 0) h = 12; vdt_append_int(b, h, 2); break; }
        case VDS_Minute: vdt_append_int(b, f.min, 0); break;
        case VDS_ZeroMinute: vdt_append_int(b, f.min, 2); break;
        case VDS_Second: vdt_append_int(b, f.sec, 0); break;
        case VDS_ZeroSecond: vdt_append_int(b, f.sec, 2); break;
        case VDS_PM: vsb_cstr(b, f.hour >= 12 ? "PM" : "AM"); break;
        case VDS_pm: vsb_cstr(b, f.hour >= 12 ? "pm" : "am"); break;
        case VDS_ISO8601TZ: case VDS_ISO8601ColonTZ: case VDS_ISO8601SecondsTZ: case VDS_ISO8601ShortTZ:
        case VDS_ISO8601ColonSecondsTZ: case VDS_NumTZ: case VDS_NumColonTZ: case VDS_NumSecondsTz:
        case VDS_NumShortTZ: case VDS_NumColonSecondsTZ: {
            bool iso = c.std == VDS_ISO8601TZ || c.std == VDS_ISO8601ColonTZ || c.std == VDS_ISO8601SecondsTZ ||
                       c.std == VDS_ISO8601ShortTZ || c.std == VDS_ISO8601ColonSecondsTZ;
            if (off == 0 && iso) { vsb_putc(b, 'Z'); break; }
            int64_t zone = off / 60;
            int64_t absoff = off;
            if (zone < 0) { vsb_putc(b, '-'); zone = -zone; absoff = -absoff; } else vsb_putc(b, '+');
            vdt_append_int(b, zone / 60, 2);
            if (c.std == VDS_ISO8601ColonTZ || c.std == VDS_NumColonTZ || c.std == VDS_ISO8601ColonSecondsTZ || c.std == VDS_NumColonSecondsTZ) vsb_putc(b, ':');
            if (c.std != VDS_NumShortTZ && c.std != VDS_ISO8601ShortTZ) vdt_append_int(b, zone % 60, 2);
            if (c.std == VDS_ISO8601SecondsTZ || c.std == VDS_NumSecondsTz || c.std == VDS_NumColonSecondsTZ || c.std == VDS_ISO8601ColonSecondsTZ) {
                if (c.std == VDS_NumColonSecondsTZ || c.std == VDS_ISO8601ColonSecondsTZ) vsb_putc(b, ':');
                vdt_append_int(b, absoff % 60, 2);
            }
            break;
        }
        case VDS_TZ:
            if (name.len > 0) { vsb_puts(b, name); break; }
            {
                int64_t zone = off / 60;
                if (zone < 0) { vsb_putc(b, '-'); zone = -zone; } else vsb_putc(b, '+');
                vdt_append_int(b, zone / 60, 2);
                vdt_append_int(b, zone % 60, 2);
            }
            break;
        case VDS_Frac0: case VDS_Frac9: vdt_append_nano(b, t.nsec, c.std, c.ndig, c.sep); break;
        }
    }
}
// The interpreter's strftimeLayout: %Y %m %d %H %M %S -> Go reference layout.
static VStr vdt_layout(VStr f) {
    VSb b = {0};
    for (int64_t i = 0; i < f.len; i++) {
        if (f.data[i] == '%' && i + 1 < f.len) {
            const char* r = NULL;
            switch (f.data[i + 1]) {
            case 'Y': r = "2006"; break;
            case 'm': r = "01"; break;
            case 'd': r = "02"; break;
            case 'H': r = "15"; break;
            case 'M': r = "04"; break;
            case 'S': r = "05"; break;
            }
            if (r) { vsb_cstr(&b, r); i++; continue; }
        }
        vsb_putc(&b, f.data[i]);
    }
    return vsb_str(&b);
}
static VStr v_dt_format(VDateTime t, VStr fmt) {
    VStr l = vdt_layout(fmt);
    VSb b = {0};
    vdt_format_to(&b, t, l.data, l.len);
    return vsb_str(&b);
}
static VStr v_dt_format_rfc3339(VDateTime t) {
    VSb b = {0};
    vdt_format_to(&b, t, "2006-01-02T15:04:05Z07:00", 25);
    return vsb_str(&b);
}
static VStr v_dt_str(VDateTime t) {
    VSb b = {0};
    vdt_format_to(&b, t, "2006-01-02 15:04:05", 19);
    return vsb_str(&b);
}
static void v_print_dt(VDateTime t) {
    VSb b = {0};
    vdt_format_to(&b, t, "2006-01-02 15:04:05", 19);
    fwrite(b.p, 1, (size_t)b.len, stdout);
    vsb_free(&b);
}

// ---- datetime.parse: time.ParseInLocation(layout, value, time.Local) ----
// time's own quote(): non-ASCII and control bytes as \x escapes.
static void vdt_quote(VSb* b, const char* s, int64_t n) {
    static const char hx[] = "0123456789abcdef";
    vsb_putc(b, '"');
    int64_t i = 0;
    while (i < n) {
        unsigned char c0 = (unsigned char)s[i];
        int sz = 1;
        int32_t c = c0;
        if (c0 >= 0x80) c = vgo_rune((const unsigned char*)s + i, n - i, &sz);
        if (c >= 0x80 || c < ' ') {
            int width = sz;
            if (c == 0xFFFD) { width = 1; if (i + 2 < n && memcmp(s + i, "\xef\xbf\xbd", 3) == 0) width = 3; }
            for (int j = 0; j < width; j++) {
                unsigned char x = (unsigned char)s[i + j];
                vsb_cstr(b, "\\x"); vsb_putc(b, hx[x >> 4]); vsb_putc(b, hx[x & 0xF]);
            }
            i += width;
            continue;
        }
        if (c == '"' || c == '\\') vsb_putc(b, '\\');
        vsb_putc(b, (char)c);
        i += sz;
    }
    vsb_putc(b, '"');
}
typedef struct { const char* p; int64_t n; } VDSl;
static inline VDSl vdsl(const char* p, int64_t n) { VDSl s = {p, n}; return s; }
static inline VDSl vdsl_from(VDSl s, int64_t i) { return vdsl(s.p + i, s.n - i); }
// Error prefix for vdt_parse_fail: "datetime.parse: " normally, or
// "datetime.parse_rfc3339: " while v_dt_parse_rfc3339 runs (parsing is
// not re-entrant, so a plain global set/restore around the call works).
static const char* vdt_parse_prefix = "datetime.parse: ";
__attribute__((noinline, cold, noreturn))
static void vdt_parse_fail(VStr layout, VStr value, VDSl lelem, VDSl velem, const char* msg, VDSl extra) {
    VSb b = {0};
    vsb_cstr(&b, vdt_parse_prefix);
    vsb_cstr(&b, "parsing time ");
    vdt_quote(&b, value.data, value.len);
    if (msg == NULL) {
        vsb_cstr(&b, " as ");
        vdt_quote(&b, layout.data, layout.len);
        vsb_cstr(&b, ": cannot parse ");
        vdt_quote(&b, velem.p, velem.n);
        vsb_cstr(&b, " as ");
        vdt_quote(&b, lelem.p, lelem.n);
    } else {
        vsb_cstr(&b, msg);
        if (extra.p) vdt_quote(&b, extra.p, extra.n);
    }
    vsb_raise(&b);
}
// time.leadingInt (digits only; overflow -> error)
static bool vdt_leading_int(VDSl s, uint64_t* x, int64_t* used) {
    uint64_t v = 0;
    int64_t i = 0;
    for (; i < s.n; i++) {
        char c = s.p[i];
        if (c < '0' || c > '9') break;
        if (v > (1ULL << 63) / 10) return false;
        v = v * 10 + (uint64_t)(c - '0');
        if (v > (1ULL << 63)) return false;
    }
    *x = v;
    *used = i;
    return true;
}
// time.atoi
static bool vdt_atoi(VDSl s, int64_t* out) {
    bool neg = false;
    if (s.n > 0 && (s.p[0] == '-' || s.p[0] == '+')) { neg = s.p[0] == '-'; s = vdsl_from(s, 1); }
    uint64_t q;
    int64_t used;
    if (!vdt_leading_int(s, &q, &used) || used != s.n) return false;
    int64_t x = (int64_t)q;
    *out = neg ? -x : x;
    return true;
}
static bool vdt_getnum(VDSl* s, bool fixed, int64_t* out) {
    if (!vdt_isdig(s->p, s->n, 0)) return false;
    if (!vdt_isdig(s->p, s->n, 1)) {
        if (fixed) return false;
        *out = s->p[0] - '0';
        *s = vdsl_from(*s, 1);
        return true;
    }
    *out = (s->p[0] - '0') * 10 + (s->p[1] - '0');
    *s = vdsl_from(*s, 2);
    return true;
}
static bool vdt_getnum3(VDSl* s, bool fixed, int64_t* out) {
    int64_t n = 0;
    int i = 0;
    for (; i < 3 && vdt_isdig(s->p, s->n, i); i++) n = n * 10 + (s->p[i] - '0');
    if (i == 0 || (fixed && i != 3)) return false;
    *out = n;
    *s = vdsl_from(*s, i);
    return true;
}
static bool vdt_match(const char* s1, const char* s2, int64_t n) {
    for (int64_t i = 0; i < n; i++) {
        unsigned char c1 = (unsigned char)s1[i], c2 = (unsigned char)s2[i];
        if (c1 != c2) {
            c1 |= 'a' - 'A';
            c2 |= 'a' - 'A';
            if (c1 != c2 || c1 < 'a' || c1 > 'z') return false;
        }
    }
    return true;
}
static int vdt_lookup(const char* const* tab, int cnt, VDSl* v) {
    for (int i = 0; i < cnt; i++) {
        int64_t k = (int64_t)strlen(tab[i]);
        if (v->n >= k && vdt_match(v->p, tab[i], k)) { *v = vdsl_from(*v, k); return i; }
    }
    return -1;
}
static bool vdt_skip(VDSl* value, VDSl prefix) {
    while (prefix.n > 0) {
        if (prefix.p[0] == ' ') {
            if (value->n > 0 && value->p[0] != ' ') return false;
            while (prefix.n > 0 && prefix.p[0] == ' ') prefix = vdsl_from(prefix, 1);
            while (value->n > 0 && value->p[0] == ' ') *value = vdsl_from(*value, 1);
            continue;
        }
        if (value->n == 0 || value->p[0] != prefix.p[0]) return false;
        prefix = vdsl_from(prefix, 1);
        *value = vdsl_from(*value, 1);
    }
    return true;
}
static inline bool vdt_comma_or_period(char c) { return c == '.' || c == ','; }
// time.parseNanoseconds: returns 0 ok, 1 errBad, 2 range error.
static int vdt_parse_nanos(VDSl value, int64_t nbytes, int64_t* ns) {
    if (!vdt_comma_or_period(value.p[0])) return 1;
    if (nbytes > 10) nbytes = 10;
    int64_t v;
    if (!vdt_atoi(vdsl(value.p + 1, nbytes - 1), &v)) return 1;
    if (v < 0) return 2;
    for (int64_t i = 0; i < 10 - nbytes; i++) v *= 10;
    *ns = v;
    return 0;
}
static int64_t vdt_parse_signed_offset(VDSl v) {
    if (v.n == 0 || (v.p[0] != '-' && v.p[0] != '+')) return 0;
    uint64_t x;
    int64_t used;
    if (!vdt_leading_int(vdsl_from(v, 1), &x, &used) || used == 0) return 0;
    if (x > 23) return 0;
    return 1 + used;
}
static bool vdt_parse_tz(VDSl v, int64_t* len) {
    if (v.n < 3) return false;
    if (v.n >= 4 && (memcmp(v.p, "ChST", 4) == 0 || memcmp(v.p, "MeST", 4) == 0)) { *len = 4; return true; }
    if (memcmp(v.p, "GMT", 3) == 0) {
        *len = v.n == 3 ? 3 : 3 + vdt_parse_signed_offset(vdsl_from(v, 3));
        return true;
    }
    if (v.p[0] == '+' || v.p[0] == '-') {
        *len = vdt_parse_signed_offset(v);
        return *len > 0;
    }
    int nu = 0;
    for (; nu < 6; nu++) {
        if (nu >= v.n) break;
        char c = v.p[nu];
        if (c < 'A' || c > 'Z') break;
    }
    switch (nu) {
    case 5: if (v.p[4] == 'T') { *len = 5; return true; } return false;
    case 4: if (v.p[3] == 'T' || memcmp(v.p, "WITA", 4) == 0) { *len = 4; return true; } return false;
    case 3: *len = 3; return true;
    }
    return false;
}
// Location.lookupName for the local zone (abbreviations seen around t).
static bool vdt_local_lookup_name(VStr name, int64_t unix, int32_t* offset) {
    static const int64_t probes[] = {0, -182, 182, -91, 91, -273, 273, -365, 365};
    for (size_t k = 0; k < sizeof probes / sizeof probes[0]; k++) {
        int32_t off;
        VStr nm;
        vdt_local_zone(unix + probes[k] * 86400, &off, &nm);
        if (v_str_eq(nm, name)) {
            int32_t off2;
            VStr nm2;
            vdt_local_zone(unix - off, &off2, &nm2);
            *offset = v_str_eq(nm2, name) ? off2 : off;
            return true;
        }
    }
    return false;
}
static VDateTime v_dt_parse(VStr str, VStr fmt) {
    VStr layoutS = vdt_layout(fmt);
    VDSl layout = vdsl(layoutS.data, layoutS.len);
    VDSl value = vdsl(str.data, str.len);
    VDSl none = {NULL, 0};
    bool amSet = false, pmSet = false;
    int64_t year = 0, month = -1, day = -1, yday = -1, hour = 0, min = 0, sec = 0, nsec = 0;
    bool zUTC = false;
    int64_t zoneOffset = -1;
    VDSl zoneName = {NULL, 0};
    for (;;) {
        VDSChunk c = vdt_next_std(layout.p, layout.n);
        VDSl prefix = vdsl(layout.p, c.pre);
        VDSl stdstr = vdsl(layout.p + c.pre, c.suf - c.pre);
        if (c.std == VDS_None) stdstr = vdsl(layout.p + layout.n, 0);
        if (!vdt_skip(&value, prefix)) vdt_parse_fail(layoutS, str, prefix, value, NULL, none);
        if (c.std == VDS_None) {
            if (value.n != 0) vdt_parse_fail(layoutS, str, none, value, ": extra text: ", value);
            break;
        }
        layout = vdsl_from(layout, c.suf);
        VDSl hold = value;
        bool bad = false;
        const char* rangeErr = NULL;
        switch (c.std) {
        case VDS_Year:
            if (value.n < 2) { bad = true; break; }
            if (!vdt_atoi(vdsl(value.p, 2), &year)) { value = vdsl_from(value, 2); bad = true; break; }
            value = vdsl_from(value, 2);
            year += year >= 69 ? 1900 : 2000;
            break;
        case VDS_LongYear:
            if (value.n < 4 || !vdt_isdig(value.p, value.n, 0)) { bad = true; break; }
            bad = !vdt_atoi(vdsl(value.p, 4), &year);
            value = vdsl_from(value, 4);
            break;
        case VDS_Month: month = vdt_lookup(vdt_short_months, 12, &value) + 1; bad = month == 0; break;
        case VDS_LongMonth: month = vdt_lookup(vdt_long_months, 12, &value) + 1; bad = month == 0; break;
        case VDS_NumMonth: case VDS_ZeroMonth:
            bad = !vdt_getnum(&value, c.std == VDS_ZeroMonth, &month);
            if (!bad && (month <= 0 || 12 < month)) rangeErr = "month";
            break;
        case VDS_WeekDay: bad = vdt_lookup(vdt_short_days, 7, &value) < 0; break;
        case VDS_LongWeekDay: bad = vdt_lookup(vdt_long_days, 7, &value) < 0; break;
        case VDS_Day: case VDS_UnderDay: case VDS_ZeroDay:
            if (c.std == VDS_UnderDay && value.n > 0 && value.p[0] == ' ') value = vdsl_from(value, 1);
            bad = !vdt_getnum(&value, c.std == VDS_ZeroDay, &day);
            break;
        case VDS_UnderYearDay: case VDS_ZeroYearDay:
            for (int i = 0; i < 2; i++) {
                if (c.std == VDS_UnderYearDay && value.n > 0 && value.p[0] == ' ') value = vdsl_from(value, 1);
            }
            bad = !vdt_getnum3(&value, c.std == VDS_ZeroYearDay, &yday);
            break;
        case VDS_Hour:
            bad = !vdt_getnum(&value, false, &hour);
            if (hour < 0 || 24 <= hour) rangeErr = "hour";
            break;
        case VDS_Hour12: case VDS_ZeroHour12:
            bad = !vdt_getnum(&value, c.std == VDS_ZeroHour12, &hour);
            if (hour < 0 || 12 < hour) rangeErr = "hour";
            break;
        case VDS_Minute: case VDS_ZeroMinute:
            bad = !vdt_getnum(&value, c.std == VDS_ZeroMinute, &min);
            if (min < 0 || 60 <= min) rangeErr = "minute";
            break;
        case VDS_Second: case VDS_ZeroSecond:
            bad = !vdt_getnum(&value, c.std == VDS_ZeroSecond, &sec);
            if (bad) break;
            if (sec < 0 || 60 <= sec) { rangeErr = "second"; break; }
            if (value.n >= 2 && vdt_comma_or_period(value.p[0]) && vdt_isdig(value.p, value.n, 1)) {
                VDSChunk nx = vdt_next_std(layout.p, layout.n);
                if (nx.std == VDS_Frac0 || nx.std == VDS_Frac9) break;
                int64_t n = 2;
                while (n < value.n && vdt_isdig(value.p, value.n, n)) n++;
                int r = vdt_parse_nanos(value, n, &nsec);
                if (r == 1) bad = true; else if (r == 2) rangeErr = "fractional second";
                value = vdsl_from(value, n);
            }
            break;
        case VDS_PM: case VDS_pm: {
            if (value.n < 2) { bad = true; break; }
            const char* P = c.std == VDS_PM ? "PM" : "pm";
            const char* A = c.std == VDS_PM ? "AM" : "am";
            if (memcmp(value.p, P, 2) == 0) pmSet = true;
            else if (memcmp(value.p, A, 2) == 0) amSet = true;
            else bad = true;
            value = vdsl_from(value, 2);
            break;
        }
        case VDS_ISO8601TZ: case VDS_ISO8601ShortTZ: case VDS_ISO8601ColonTZ: case VDS_ISO8601SecondsTZ: case VDS_ISO8601ColonSecondsTZ:
            if (value.n >= 1 && value.p[0] == 'Z') { value = vdsl_from(value, 1); zUTC = true; break; }
            /* fallthrough */
        case VDS_NumTZ: case VDS_NumShortTZ: case VDS_NumColonTZ: case VDS_NumSecondsTz: case VDS_NumColonSecondsTZ: {
            VDSl sign, hh, mm, ss;
            VDSl zero2 = vdsl("00", 2);
            if (c.std == VDS_ISO8601ColonTZ || c.std == VDS_NumColonTZ) {
                if (value.n < 6 || value.p[3] != ':') { bad = true; break; }
                sign = vdsl(value.p, 1); hh = vdsl(value.p + 1, 2); mm = vdsl(value.p + 4, 2); ss = zero2; value = vdsl_from(value, 6);
            } else if (c.std == VDS_NumShortTZ || c.std == VDS_ISO8601ShortTZ) {
                if (value.n < 3) { bad = true; break; }
                sign = vdsl(value.p, 1); hh = vdsl(value.p + 1, 2); mm = zero2; ss = zero2; value = vdsl_from(value, 3);
            } else if (c.std == VDS_ISO8601ColonSecondsTZ || c.std == VDS_NumColonSecondsTZ) {
                if (value.n < 9 || value.p[3] != ':' || value.p[6] != ':') { bad = true; break; }
                sign = vdsl(value.p, 1); hh = vdsl(value.p + 1, 2); mm = vdsl(value.p + 4, 2); ss = vdsl(value.p + 7, 2); value = vdsl_from(value, 9);
            } else if (c.std == VDS_ISO8601SecondsTZ || c.std == VDS_NumSecondsTz) {
                if (value.n < 7) { bad = true; break; }
                sign = vdsl(value.p, 1); hh = vdsl(value.p + 1, 2); mm = vdsl(value.p + 3, 2); ss = vdsl(value.p + 5, 2); value = vdsl_from(value, 7);
            } else {
                if (value.n < 5) { bad = true; break; }
                sign = vdsl(value.p, 1); hh = vdsl(value.p + 1, 2); mm = vdsl(value.p + 3, 2); ss = zero2; value = vdsl_from(value, 5);
            }
            int64_t hr = 0, mi = 0, se = 0;
            bad = !vdt_getnum(&hh, true, &hr);
            if (!bad) { bad = !vdt_getnum(&mm, true, &mi); if (!bad) bad = !vdt_getnum(&ss, true, &se); }
            if (hr > 24) rangeErr = "time zone offset hour";
            if (mi > 60) rangeErr = "time zone offset minute";
            if (se > 60) rangeErr = "time zone offset second";
            zoneOffset = (hr * 60 + mi) * 60 + se;
            if (sign.p[0] == '-') zoneOffset = -zoneOffset;
            else if (sign.p[0] != '+') bad = true;
            break;
        }
        case VDS_TZ: {
            if (value.n >= 3 && memcmp(value.p, "UTC", 3) == 0) { zUTC = true; value = vdsl_from(value, 3); break; }
            int64_t n = 0;
            if (!vdt_parse_tz(value, &n)) { bad = true; break; }
            zoneName = vdsl(value.p, n);
            value = vdsl_from(value, n);
            break;
        }
        case VDS_Frac0: {
            int64_t nd = 1 + c.ndig;
            if (value.n < nd) { bad = true; break; }
            int r = vdt_parse_nanos(value, nd, &nsec);
            if (r == 1) bad = true; else if (r == 2) rangeErr = "fractional second";
            value = vdsl_from(value, nd);
            break;
        }
        case VDS_Frac9: {
            if (value.n < 2 || !vdt_comma_or_period(value.p[0]) || value.p[1] < '0' || value.p[1] > '9') break;
            int64_t i = 0;
            while (i + 1 < value.n && value.p[i + 1] >= '0' && value.p[i + 1] <= '9') i++;
            int r = vdt_parse_nanos(value, 1 + i, &nsec);
            if (r == 1) bad = true; else if (r == 2) rangeErr = "fractional second";
            value = vdsl_from(value, 1 + i);
            break;
        }
        }
        if (rangeErr) {
            char msg[64];
            snprintf(msg, sizeof msg, ": %s out of range", rangeErr);
            vdt_parse_fail(layoutS, str, stdstr, value, msg, none);
        }
        if (bad) vdt_parse_fail(layoutS, str, stdstr, hold, NULL, none);
    }
    if (pmSet && hour < 12) hour += 12;
    else if (amSet && hour == 12) hour = 0;
    if (yday >= 0) {
        int64_t d = 0, m = 0;
        if (vdt_is_leap(year)) {
            if (yday == 31 + 29) { m = 2; d = 29; }
            else if (yday > 31 + 29) yday--;
        }
        if (yday < 1 || yday > 365) vdt_parse_fail(layoutS, str, none, value, ": day-of-year out of range", none);
        if (m == 0) {
            m = (yday - 1) / 31 + 1;
            if (vdt_days_before(m + 1) < yday) m++;
            d = yday - vdt_days_before(m);
        }
        if (month >= 0 && month != m) vdt_parse_fail(layoutS, str, none, value, ": day-of-year does not match month", none);
        month = m;
        if (day >= 0 && day != d) vdt_parse_fail(layoutS, str, none, value, ": day-of-year does not match day", none);
        day = d;
    } else {
        if (month < 0) month = 1;
        if (day < 0) day = 1;
    }
    if (day < 1 || day > vdt_days_in(month, year)) vdt_parse_fail(layoutS, str, none, value, ": day out of range", none);
    VStr empty = v_str_lit("", 0);
    if (zUTC) return vdt_date(year, month, day, hour, min, sec, nsec, VDT_UTC, 0, empty);
    if (zoneOffset != -1) {
        VDateTime t = vdt_date(year, month, day, hour, min, sec, nsec, VDT_UTC, 0, empty);
        t.sec -= zoneOffset;
        int32_t off;
        VStr nm;
        vdt_local_zone(t.sec, &off, &nm);
        VStr zn = vdm_copy(zoneName.p ? zoneName.p : "", zoneName.n);
        if (off == zoneOffset && (zn.len == 0 || v_str_eq(nm, zn))) { t.loc = VDT_LOCAL; return t; }
        t.loc = VDT_FIXED;
        t.off = (int32_t)zoneOffset;
        t.zone = zn;
        return t;
    }
    if (zoneName.n > 0) {
        VDateTime t = vdt_date(year, month, day, hour, min, sec, nsec, VDT_UTC, 0, empty);
        VStr zn = vdm_copy(zoneName.p, zoneName.n);
        int32_t off = 0;
        if (vdt_local_lookup_name(zn, t.sec, &off)) { t.sec -= off; t.loc = VDT_LOCAL; return t; }
        int64_t goff = 0;
        if (zn.len > 3 && memcmp(zn.data, "GMT", 3) == 0) {
            int64_t h = 0;
            (void)vdt_atoi(vdsl(zn.data + 3, zn.len - 3), &h);
            goff = h * 3600;
        }
        t.loc = VDT_FIXED;
        t.off = (int32_t)goff;
        t.zone = zn;
        return t;
    }
    return vdt_date(year, month, day, hour, min, sec, nsec, VDT_LOCAL, 0, empty);
}
static VDateTime v_dt_parse_rfc3339(VStr str) {
    const char* prev = vdt_parse_prefix;
    vdt_parse_prefix = "datetime.parse_rfc3339: ";
    VDateTime t = v_dt_parse(str, v_str_lit("2006-01-02T15:04:05Z07:00", 25));
    vdt_parse_prefix = prev;
    return t;
}
`
