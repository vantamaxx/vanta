// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
)

// The --opt runtime for net, http and proc: POSIX sockets, one detached
// pthread per HTTP connection, posix_spawn for processes. Vanta code runs
// under a global lock once a server exists (see vrt_gil_*), so handlers are
// serialized exactly like the interpreter's per-server handler mutex.

var (
	optNetRuntimeOnce sync.Once
	optNetRuntimeSrc  string
)

// optNetRuntime returns the C source, with net/http's status texts spliced in.
func optNetRuntime() string {
	optNetRuntimeOnce.Do(func() {
		var b strings.Builder
		b.WriteString("static const char* vrt_status_text(int code) {\n    switch (code) {\n")
		for c := 100; c <= 999; c++ {
			if t := http.StatusText(c); t != "" {
				fmt.Fprintf(&b, "    case %d: return %q;\n", c, t)
			}
		}
		b.WriteString("    }\n    return \"\";\n}\n")
		optNetRuntimeSrc = strings.Replace(optRtNetC, "//@@VRT_STATUS_TEXT@@", b.String(), 1)
	})
	return optNetRuntimeSrc
}

const optRtNetC = `// ---- net / http / proc runtime (POSIX sockets, pthreads, posix_spawn) ----
#include <errno.h>
#include <fcntl.h>
#include <netdb.h>
#include <poll.h>
#include <signal.h>
#include <spawn.h>
#include <stdarg.h>
#include <strings.h>
#include <arpa/inet.h>
#include <net/if.h>
#include <netinet/in.h>
#include <netinet/tcp.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/time.h>
#include <sys/types.h>
#include <sys/wait.h>
#ifdef VRT_HAVE_OPENSSL
#include <openssl/ssl.h>
#include <openssl/err.h>
#endif
extern char** environ;

// Global interpreter lock: taken by the main thread when the first HTTP server
// starts. Server threads take it to run handlers; every blocking call below
// releases it, so Vanta code (and its bump allocator) never runs concurrently.
// The lock state itself lives in the cover redirect (opt_cover_rt.go), ahead
// of the fiber runtime, whose switching releases/reacquires it on park/resume.
static void vrt_gil_activate(void) {
    if (vrt_gil_on) {
        if (!vrt_gil_held) {
            pthread_mutex_lock(&vrt_gil_mu);
            vrt_gil_held = true;
        }
        return;
    }
    pthread_mutex_lock(&vrt_gil_mu);
    // Another thread may have activated while we waited for the lock; the
    // acquisition above still makes this thread a holder either way.
    vrt_gil_on = 1;
    vrt_gil_held = true;
}
// Called before every blocking operation: pending output becomes visible
// (the interpreter writes unbuffered) and other threads may run Vanta code.
static bool vrt_gil_release(void) {
    fflush(stdout);
    if (!vrt_gil_held) return false;
    vrt_gil_held = false;
    pthread_mutex_unlock(&vrt_gil_mu);
    return true;
}
static void vrt_gil_reacquire(bool had) {
    if (!had) return;
    pthread_mutex_lock(&vrt_gil_mu);
    vrt_gil_held = true;
}

// ---- small heap buffers (no GIL needed) ----
typedef struct { char* p; int64_t n, cap; } VRtBuf;
static void vrt_buf_add(VRtBuf* b, const void* s, int64_t n) {
    if (n <= 0) return;
    if (b->n + n + 1 > b->cap) {
        int64_t nc = b->cap ? b->cap * 2 : 256;
        while (nc < b->n + n + 1) nc *= 2;
        char* q = (char*)realloc(b->p, (size_t)nc);
        if (!q) vrt_die("out of memory");
        b->p = q;
        b->cap = nc;
    }
    memcpy(b->p + b->n, s, (size_t)n);
    b->n += n;
    b->p[b->n] = 0;
}
static void vrt_buf_str(VRtBuf* b, const char* s) { vrt_buf_add(b, s, (int64_t)strlen(s)); }
static void vrt_buf_fmt(VRtBuf* b, const char* fmt, ...) {
    char tmp[512];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(tmp, sizeof tmp, fmt, ap);
    va_end(ap);
    if (n < 0) return;
    if (n < (int)sizeof tmp) { vrt_buf_add(b, tmp, n); return; }
    char* big = (char*)malloc((size_t)n + 1);
    if (!big) vrt_die("out of memory");
    va_start(ap, fmt);
    vsnprintf(big, (size_t)n + 1, fmt, ap);
    va_end(ap);
    vrt_buf_add(b, big, n);
    free(big);
}
static void vrt_buf_free(VRtBuf* b) { free(b->p); b->p = NULL; b->n = b->cap = 0; }

#ifdef VRT_HAVE_OPENSSL
// Defined in the TLS chunk spliced after this runtime (opt_sys_codegen.go).
static SSL* vrt_tls_handshake(int fd, const char* hostname, const char* addr, int64_t deadline, VRtBuf* err, bool* timed_out);
static int vrt_tls_write_all(SSL* ssl, const char* p, int64_t n);
static int vrt_tls_read_some(SSL* ssl, int fd, int64_t deadline, char* buf, int64_t cap, ssize_t* out_n, int* err_out, VRtBuf* errbuf);
#endif

// Copy heap bytes into a Vanta string (caller holds the GIL, if any).
static VStr vrt_arena_str(const char* s, int64_t n) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)n + 1);
    if (n > 0) memcpy(p, s, (size_t)n);
    p[n] = 0;
    return v_str_lit(p, n);
}
static char* vrt_cstr(VStr s) {
    char* p = (char*)malloc((size_t)s.len + 1);
    if (!p) vrt_die("out of memory");
    if (s.len > 0) memcpy(p, s.data, (size_t)s.len);
    p[s.len] = 0;
    return p;
}

// Raise a runtime error built from a heap message (caller holds the GIL).
__attribute__((noreturn))
static void vrt_raise_buf(VRtBuf* b) {
    VStr m = vrt_arena_str(b->p ? b->p : "", b->n);
    vrt_buf_free(b);
    vrt_raise(m, "runtime error: ");
}

// errno text the way Go prints syscall errors (lower-case first letter).
static void vrt_buf_errno(VRtBuf* b, int e) {
    char tmp[256];
    const char* s = strerror(e);
    snprintf(tmp, sizeof tmp, "%s", s ? s : "unknown error");
    if (tmp[0] >= 'A' && tmp[0] <= 'Z' && !(tmp[1] >= 'A' && tmp[1] <= 'Z')) tmp[0] = (char)(tmp[0] - 'A' + 'a');
    vrt_buf_str(b, tmp);
}

static void vrt_ignore_sigpipe(int fd) {
#ifdef SO_NOSIGPIPE
    int one = 1;
    setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, sizeof one);
#else
    (void)fd;
#endif
}
#ifdef MSG_NOSIGNAL
#define VRT_SEND_FLAGS MSG_NOSIGNAL
#else
#define VRT_SEND_FLAGS 0
#endif

static int64_t vrt_now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

// Write all bytes; returns 0 or an errno.
static int vrt_send_all(int fd, const char* p, int64_t n) {
    while (n > 0) {
        ssize_t w = send(fd, p, (size_t)n, VRT_SEND_FLAGS);
        if (w < 0) {
            if (errno == EINTR) continue;
            return errno;
        }
        p += w;
        n -= w;
    }
    return 0;
}

// Wait until fd is readable/writable or the deadline (ms, 0 = none) passes.
// Returns 1 ready, 0 timeout, -1 error.
static int vrt_wait_fd(int fd, short ev, int64_t deadline) {
    for (;;) {
        int to = -1;
        if (deadline > 0) {
            int64_t left = deadline - vrt_now_ms();
            if (left <= 0) return 0;
            to = left > 1000000 ? 1000000 : (int)left;
        }
        struct pollfd pf = {fd, ev, 0};
        int r = poll(&pf, 1, to);
        if (r < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (r == 0) {
            if (deadline > 0 && vrt_now_ms() >= deadline) return 0;
            continue;
        }
        return 1;
    }
}

// ---- addresses ----
static void vrt_fmt_addr(const struct sockaddr* sa, char* out, size_t n) {
    char ip[INET6_ADDRSTRLEN + IF_NAMESIZE + 2];
    if (sa->sa_family == AF_INET) {
        const struct sockaddr_in* s4 = (const struct sockaddr_in*)sa;
        inet_ntop(AF_INET, &s4->sin_addr, ip, sizeof ip);
        snprintf(out, n, "%s:%d", ip, ntohs(s4->sin_port));
    } else if (sa->sa_family == AF_INET6) {
        const struct sockaddr_in6* s6 = (const struct sockaddr_in6*)sa;
        if (IN6_IS_ADDR_V4MAPPED(&s6->sin6_addr)) {
            inet_ntop(AF_INET, (const unsigned char*)&s6->sin6_addr + 12, ip, sizeof ip);
            snprintf(out, n, "%s:%d", ip, ntohs(s6->sin6_port));
        } else {
            inet_ntop(AF_INET6, &s6->sin6_addr, ip, sizeof ip);
            if (s6->sin6_scope_id != 0) {
                char ifn[IF_NAMESIZE];
                size_t l = strlen(ip);
                if (if_indextoname(s6->sin6_scope_id, ifn)) snprintf(ip + l, sizeof ip - l, "%%%s", ifn);
                else snprintf(ip + l, sizeof ip - l, "%%%u", (unsigned)s6->sin6_scope_id);
            }
            snprintf(out, n, "[%s]:%d", ip, ntohs(s6->sin6_port));
        }
    } else {
        snprintf(out, n, "?");
    }
}

typedef struct {
    struct sockaddr_storage ss[16];
    socklen_t len[16];
    int n;
} VRtAddrs;

// Go: net.SplitHostPort + port / host resolution. On failure fills err with
// the text that follows "<op> tcp: " in Go's message and returns false.
static bool vrt_resolve(const char* addr, bool listen, VRtAddrs* out, VRtBuf* err) {
    const char* colon = strrchr(addr, ':');
    char host[512];
    const char* port;
    if (colon == NULL) {
        vrt_buf_fmt(err, "address %s: missing port in address", addr);
        return false;
    }
    if (addr[0] == '[') {
        const char* rb = strchr(addr, ']');
        if (rb == NULL) { vrt_buf_fmt(err, "address %s: missing ']' in address", addr); return false; }
        if (rb + 1 != colon) {
            if (rb[1] == 0) vrt_buf_fmt(err, "address %s: missing port in address", addr);
            else if (rb[1] == ':') vrt_buf_fmt(err, "address %s: too many colons in address", addr);
            else vrt_buf_fmt(err, "address %s: missing port in address", addr);
            return false;
        }
        size_t hl = (size_t)(rb - addr - 1);
        if (hl >= sizeof host) hl = sizeof host - 1;
        memcpy(host, addr + 1, hl);
        host[hl] = 0;
    } else {
        size_t hl = (size_t)(colon - addr);
        if (memchr(addr, ':', hl) != NULL) { vrt_buf_fmt(err, "address %s: too many colons in address", addr); return false; }
        if (hl >= sizeof host) hl = sizeof host - 1;
        memcpy(host, addr, hl);
        host[hl] = 0;
    }
    port = colon + 1;
    long pnum = -1;
    if (*port == 0) {
        pnum = 0;
    } else {
        bool digits = true;
        for (const char* q = port; *q; q++) if (*q < '0' || *q > '9') digits = false;
        if (digits) {
            pnum = strlen(port) > 6 ? 100000 : strtol(port, NULL, 10);
            if (pnum > 65535) { vrt_buf_fmt(err, "address %s: invalid port", port); return false; }
        } else {
            struct servent* se = getservbyname(port, "tcp");
            if (se == NULL) { vrt_buf_fmt(err, "lookup tcp/%s: unknown port", port); return false; }
            pnum = ntohs((uint16_t)se->s_port);
        }
    }
    out->n = 0;
    if (host[0] == 0) {
        if (listen) {
            struct sockaddr_in6* s6 = (struct sockaddr_in6*)&out->ss[0];
            memset(s6, 0, sizeof *s6);
            s6->sin6_family = AF_INET6;
            s6->sin6_addr = in6addr_any;
            s6->sin6_port = htons((uint16_t)pnum);
            out->len[0] = sizeof *s6;
            struct sockaddr_in* s4 = (struct sockaddr_in*)&out->ss[1];
            memset(s4, 0, sizeof *s4);
            s4->sin_family = AF_INET;
            s4->sin_addr.s_addr = htonl(INADDR_ANY);
            s4->sin_port = htons((uint16_t)pnum);
            out->len[1] = sizeof *s4;
            out->n = 2;
        } else {
            struct sockaddr_in* s4 = (struct sockaddr_in*)&out->ss[0];
            memset(s4, 0, sizeof *s4);
            s4->sin_family = AF_INET;
            s4->sin_addr.s_addr = htonl(INADDR_LOOPBACK);
            s4->sin_port = htons((uint16_t)pnum);
            out->len[0] = sizeof *s4;
            out->n = 1;
        }
        return true;
    }
    struct addrinfo hints, *res = NULL;
    memset(&hints, 0, sizeof hints);
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    int rc = getaddrinfo(host, NULL, &hints, &res);
    if (rc != 0 || res == NULL) {
        vrt_buf_fmt(err, "lookup %s: no such host", host);
        return false;
    }
    // IPv4 first (Go prefers IPv4 for listen and tries it first for dial).
    for (int pass = 0; pass < 2; pass++) {
        for (struct addrinfo* ai = res; ai && out->n < 16; ai = ai->ai_next) {
            int want = pass == 0 ? AF_INET : AF_INET6;
            if (ai->ai_family != want) continue;
            memcpy(&out->ss[out->n], ai->ai_addr, ai->ai_addrlen);
            out->len[out->n] = (socklen_t)ai->ai_addrlen;
            if (ai->ai_family == AF_INET) ((struct sockaddr_in*)&out->ss[out->n])->sin_port = htons((uint16_t)pnum);
            else ((struct sockaddr_in6*)&out->ss[out->n])->sin6_port = htons((uint16_t)pnum);
            out->n++;
        }
    }
    freeaddrinfo(res);
    if (out->n == 0) { vrt_buf_fmt(err, "lookup %s: no such host", host); return false; }
    if (listen) out->n = 1;
    return true;
}

// Listen on addr; returns fd or -1 with err filled ("listen tcp ...: ...").
static int vrt_listen_fd(const char* addr, VRtBuf* err, char* bound, size_t boundn) {
    VRtAddrs as;
    VRtBuf e = {0};
    if (!vrt_resolve(addr, true, &as, &e)) {
        vrt_buf_str(err, "listen tcp: ");
        vrt_buf_add(err, e.p, e.n);
        vrt_buf_free(&e);
        return -1;
    }
    int last = 0;
    char shown[128];
    for (int i = 0; i < as.n; i++) {
        struct sockaddr* sa = (struct sockaddr*)&as.ss[i];
        vrt_fmt_addr(sa, shown, sizeof shown);
        int fd = socket(sa->sa_family, SOCK_STREAM, 0);
        if (fd < 0) { last = errno; continue; }
        fcntl(fd, F_SETFD, FD_CLOEXEC);
        int one = 1;
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &one, sizeof one);
        if (sa->sa_family == AF_INET6) {
            int zero = 0;
            setsockopt(fd, IPPROTO_IPV6, IPV6_V6ONLY, &zero, sizeof zero);
        }
        if (bind(fd, sa, as.len[i]) != 0) {
            last = errno;
            close(fd);
            if (i + 1 < as.n) continue;
            vrt_buf_fmt(err, "listen tcp %s: bind: ", shown);
            vrt_buf_errno(err, last);
            return -1;
        }
        if (listen(fd, 128) != 0) {
            last = errno;
            close(fd);
            vrt_buf_fmt(err, "listen tcp %s: listen: ", shown);
            vrt_buf_errno(err, last);
            return -1;
        }
        struct sockaddr_storage got;
        socklen_t gl = sizeof got;
        getsockname(fd, (struct sockaddr*)&got, &gl);
        vrt_fmt_addr((struct sockaddr*)&got, bound, boundn);
        return fd;
    }
    vrt_buf_fmt(err, "listen tcp %s: socket: ", addr);
    vrt_buf_errno(err, last);
    return -1;
}

// Connect to addr; returns fd or -1 with err filled ("dial tcp ...: ...").
static int vrt_dial_fd(const char* addr, int64_t deadline, VRtBuf* err, bool* timed_out) {
    VRtAddrs as;
    VRtBuf e = {0};
    if (timed_out) *timed_out = false;
    if (!vrt_resolve(addr, false, &as, &e)) {
        vrt_buf_str(err, "dial tcp: ");
        vrt_buf_add(err, e.p, e.n);
        vrt_buf_free(&e);
        return -1;
    }
    int last = ECONNREFUSED;
    char shown[128] = "";
    for (int i = 0; i < as.n; i++) {
        struct sockaddr* sa = (struct sockaddr*)&as.ss[i];
        vrt_fmt_addr(sa, shown, sizeof shown);
        int fd = socket(sa->sa_family, SOCK_STREAM, 0);
        if (fd < 0) { last = errno; continue; }
        fcntl(fd, F_SETFD, FD_CLOEXEC);
        vrt_ignore_sigpipe(fd);
        int fl = fcntl(fd, F_GETFL, 0);
        fcntl(fd, F_SETFL, fl | O_NONBLOCK);
        int rc = connect(fd, sa, as.len[i]);
        if (rc != 0 && errno != EINPROGRESS) { last = errno; close(fd); continue; }
        if (rc != 0) {
            int w = vrt_wait_fd(fd, POLLOUT, deadline);
            if (w == 0) {
                close(fd);
                if (timed_out) *timed_out = true;
                vrt_buf_fmt(err, "dial tcp %s: i/o timeout", shown);
                return -1;
            }
            int soerr = 0;
            socklen_t sl = sizeof soerr;
            getsockopt(fd, SOL_SOCKET, SO_ERROR, &soerr, &sl);
            if (soerr != 0) { last = soerr; close(fd); continue; }
        }
        fcntl(fd, F_SETFL, fl);
        int one = 1;
        setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &one, sizeof one);
        return fd;
    }
    vrt_buf_fmt(err, "dial tcp %s: connect: ", shown);
    vrt_buf_errno(err, last);
    return -1;
}

// ---- net module ----
typedef struct VListener { int fd; char addr[128]; } VListener;
typedef struct VConn {
    int fd;
    char* rbuf;
    int64_t rlen, rpos, rcap;
    char local[128], remote[128];
} VConn;

static VListener* v_net_listen(VStr addr) {
#ifdef VRT_SANDBOX_NO_NET
    vrt_rt_error("sandbox: network access denied");
#endif
    char* a = vrt_cstr(addr);
    VRtBuf err = {0};
    VListener* l = (VListener*)calloc(1, sizeof(VListener));
    if (!l) vrt_die("out of memory");
    l->fd = vrt_listen_fd(a, &err, l->addr, sizeof l->addr);
    free(a);
    if (l->fd < 0) {
        free(l);
        VRtBuf m = {0};
        vrt_buf_str(&m, "net.listen: ");
        vrt_buf_add(&m, err.p, err.n);
        vrt_buf_free(&err);
        vrt_raise_buf(&m);
    }
    return l;
}

static VConn* vrt_conn_new(int fd) {
    VConn* c = (VConn*)calloc(1, sizeof(VConn));
    if (!c) vrt_die("out of memory");
    c->fd = fd;
    struct sockaddr_storage ss;
    socklen_t sl = sizeof ss;
    if (getsockname(fd, (struct sockaddr*)&ss, &sl) == 0) vrt_fmt_addr((struct sockaddr*)&ss, c->local, sizeof c->local);
    sl = sizeof ss;
    if (getpeername(fd, (struct sockaddr*)&ss, &sl) == 0) vrt_fmt_addr((struct sockaddr*)&ss, c->remote, sizeof c->remote);
    return c;
}

static VConn* v_net_dial(VStr addr) {
#ifdef VRT_SANDBOX_NO_NET
    vrt_rt_error("sandbox: network access denied");
#endif
    char* a = vrt_cstr(addr);
    VRtBuf err = {0};
    bool had = vrt_gil_release();
    int fd = vrt_dial_fd(a, 0, &err, NULL);
    vrt_gil_reacquire(had);
    free(a);
    if (fd < 0) {
        VRtBuf m = {0};
        vrt_buf_str(&m, "net.dial: ");
        vrt_buf_add(&m, err.p, err.n);
        vrt_buf_free(&err);
        vrt_raise_buf(&m);
    }
    return vrt_conn_new(fd);
}

static VConn* v_listener_accept(VListener* l) {
    if (l->fd < 0) {
        VRtBuf m = {0};
        vrt_buf_fmt(&m, "accept: accept tcp %s: use of closed network connection", l->addr);
        vrt_raise_buf(&m);
    }
    bool had = vrt_gil_release();
    int fd;
    int e = 0;
    for (;;) {
        fd = accept(l->fd, NULL, NULL);
        if (fd < 0 && (errno == EINTR || errno == ECONNABORTED)) continue;
        if (fd < 0) e = errno;
        break;
    }
    vrt_gil_reacquire(had);
    if (fd < 0) {
        VRtBuf m = {0};
        vrt_buf_fmt(&m, "accept: accept tcp %s: ", l->addr);
        vrt_buf_errno(&m, e);
        vrt_raise_buf(&m);
    }
    fcntl(fd, F_SETFD, FD_CLOEXEC);
    vrt_ignore_sigpipe(fd);
    return vrt_conn_new(fd);
}

static VStr v_listener_addr(VListener* l) { return vrt_arena_str(l->addr, (int64_t)strlen(l->addr)); }
static void v_listener_close(VListener* l) {
    if (l->fd >= 0) { close(l->fd); l->fd = -1; }
}

static VStr v_conn_read(VConn* c, int64_t n) {
    if (n <= 0) n = 1;
    if (c->fd < 0) return v_str_lit("", 0);
    char* tmp = (char*)malloc((size_t)n);
    if (!tmp) vrt_die("out of memory");
    bool had = vrt_gil_release();
    ssize_t r;
    do { r = recv(c->fd, tmp, (size_t)n, 0); } while (r < 0 && errno == EINTR);
    vrt_gil_reacquire(had);
    VStr s = r > 0 ? vrt_arena_str(tmp, r) : v_str_lit("", 0);
    free(tmp);
    return s;
}

// bufio.Reader.ReadString('\n') with the trailing "\n" / "\r" removed.
static VStr v_conn_read_line(VConn* c) {
    VRtBuf line = {0};
    bool had = vrt_gil_release();
    bool failed = false;
    for (;;) {
        if (c->rpos < c->rlen) {
            char* nl = memchr(c->rbuf + c->rpos, '\n', (size_t)(c->rlen - c->rpos));
            int64_t take = nl ? (nl - (c->rbuf + c->rpos)) + 1 : c->rlen - c->rpos;
            vrt_buf_add(&line, c->rbuf + c->rpos, take);
            c->rpos += take;
            if (nl) break;
        }
        if (c->fd < 0) { failed = true; break; }
        if (c->rcap == 0) {
            c->rcap = 4096;
            c->rbuf = (char*)malloc((size_t)c->rcap);
            if (!c->rbuf) vrt_die("out of memory");
        }
        ssize_t r;
        do { r = recv(c->fd, c->rbuf, (size_t)c->rcap, 0); } while (r < 0 && errno == EINTR);
        if (r <= 0) { failed = true; break; }
        c->rlen = r;
        c->rpos = 0;
    }
    vrt_gil_reacquire(had);
    (void)failed;
    int64_t n = line.n;
    if (n > 0 && line.p[n - 1] == '\n') n--;
    if (n > 0 && line.p[n - 1] == '\r') n--;
    VStr s = vrt_arena_str(line.p ? line.p : "", n);
    vrt_buf_free(&line);
    return s;
}

static int64_t v_conn_write(VConn* c, VStr s) {
    if (c->fd < 0) {
        VRtBuf m = {0};
        vrt_buf_fmt(&m, "write: write tcp %s->%s: use of closed network connection", c->local, c->remote);
        vrt_raise_buf(&m);
    }
    bool had = vrt_gil_release();
    int e = vrt_send_all(c->fd, s.data, s.len);
    vrt_gil_reacquire(had);
    if (e != 0) {
        VRtBuf m = {0};
        vrt_buf_fmt(&m, "write: write tcp %s->%s: write: ", c->local, c->remote);
        vrt_buf_errno(&m, e);
        vrt_raise_buf(&m);
    }
    return s.len;
}

static void v_conn_close(VConn* c) {
    if (c->fd >= 0) { close(c->fd); c->fd = -1; }
}

// ---- HTTP: headers ----
typedef struct { char** k; char** v; int64_t n, cap; } VRtHdrs;

static void vrt_hdrs_add(VRtHdrs* h, const char* k, int64_t kn, const char* v, int64_t vn) {
    if (h->n == h->cap) {
        h->cap = h->cap ? h->cap * 2 : 16;
        h->k = (char**)realloc(h->k, (size_t)h->cap * sizeof(char*));
        h->v = (char**)realloc(h->v, (size_t)h->cap * sizeof(char*));
        if (!h->k || !h->v) vrt_die("out of memory");
    }
    char* kk = (char*)malloc((size_t)kn + 1);
    char* vv = (char*)malloc((size_t)vn + 1);
    if (!kk || !vv) vrt_die("out of memory");
    memcpy(kk, k, (size_t)kn); kk[kn] = 0;
    memcpy(vv, v, (size_t)vn); vv[vn] = 0;
    h->k[h->n] = kk;
    h->v[h->n] = vv;
    h->n++;
}
static int64_t vrt_hdrs_find(const VRtHdrs* h, const char* k) {
    for (int64_t i = 0; i < h->n; i++) if (strcmp(h->k[i], k) == 0) return i;
    return -1;
}
static const char* vrt_hdrs_get(const VRtHdrs* h, const char* k) {
    int64_t i = vrt_hdrs_find(h, k);
    return i < 0 ? NULL : h->v[i];
}
static void vrt_hdrs_del(VRtHdrs* h, const char* k) {
    int64_t w = 0;
    for (int64_t i = 0; i < h->n; i++) {
        if (strcmp(h->k[i], k) == 0) { free(h->k[i]); free(h->v[i]); continue; }
        h->k[w] = h->k[i];
        h->v[w] = h->v[i];
        w++;
    }
    h->n = w;
}
// Header.Set: replace every value of k by v.
static void vrt_hdrs_set(VRtHdrs* h, const char* k, const char* v) {
    vrt_hdrs_del(h, k);
    vrt_hdrs_add(h, k, (int64_t)strlen(k), v, (int64_t)strlen(v));
}
static void vrt_hdrs_free(VRtHdrs* h) {
    for (int64_t i = 0; i < h->n; i++) { free(h->k[i]); free(h->v[i]); }
    free(h->k);
    free(h->v);
    memset(h, 0, sizeof *h);
}

static bool vrt_tchar(unsigned char c) {
    if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) return true;
    return c != 0 && strchr("!#$%&'*+-.^_|~", c) != NULL ? true : c == 0x60;
}

// net/textproto.CanonicalMIMEHeaderKey (in place on a heap copy).
static char* vrt_canon_key(const char* s, int64_t n, bool* ok) {
    char* a = (char*)malloc((size_t)n + 1);
    if (!a) vrt_die("out of memory");
    memcpy(a, s, (size_t)n);
    a[n] = 0;
    if (ok) *ok = n > 0;
    for (int64_t i = 0; i < n; i++) {
        if (!vrt_tchar((unsigned char)a[i])) {
            if (ok) *ok = false;
            return a;
        }
    }
    bool upper = true;
    for (int64_t i = 0; i < n; i++) {
        char c = a[i];
        if (upper && c >= 'a' && c <= 'z') c = (char)(c - 32);
        else if (!upper && c >= 'A' && c <= 'Z') c = (char)(c + 32);
        a[i] = c;
        upper = c == '-';
    }
    return a;
}

static int vrt_strcmp_p(const void* a, const void* b) {
    return strcmp(**(char* const* const*)a, **(char* const* const*)b);
}

// Write headers sorted by key (Go: Header.writeSubset), skipping excluded keys.
static void vrt_hdrs_write(VRtBuf* out, const VRtHdrs* h, const char* const* exclude) {
    char*** idx = (char***)malloc((size_t)(h->n > 0 ? h->n : 1) * sizeof(char**));
    if (!idx) vrt_die("out of memory");
    int64_t m = 0;
    for (int64_t i = 0; i < h->n; i++) {
        bool skip = false;
        for (int j = 0; exclude && exclude[j]; j++) if (strcmp(h->k[i], exclude[j]) == 0) skip = true;
        if (!skip) idx[m++] = &h->k[i];
    }
    // stable for equal keys: insertion order kept via index tie-break
    for (int64_t i = 1; i < m; i++) {
        char** x = idx[i];
        int64_t j = i - 1;
        while (j >= 0 && strcmp(*idx[j], *x) > 0) { idx[j + 1] = idx[j]; j--; }
        idx[j + 1] = x;
    }
    for (int64_t i = 0; i < m; i++) {
        int64_t pos = idx[i] - h->k;
        vrt_buf_str(out, h->k[pos]);
        vrt_buf_add(out, ": ", 2);
        // newlines in values become spaces, surrounding space trimmed
        const char* v = h->v[pos];
        int64_t vn = (int64_t)strlen(v);
        while (vn > 0 && (v[0] == ' ' || v[0] == '\t')) { v++; vn--; }
        while (vn > 0 && (v[vn - 1] == ' ' || v[vn - 1] == '\t')) vn--;
        for (int64_t k = 0; k < vn; k++) {
            char c = v[k];
            if (c == '\r' || c == '\n') c = ' ';
            vrt_buf_add(out, &c, 1);
        }
        vrt_buf_add(out, "\r\n", 2);
    }
    free(idx);
}

// ---- HTTP: buffered reader with deadline ----
typedef struct {
    int fd;
#ifdef VRT_HAVE_OPENSSL
    SSL* ssl;           // non-NULL for https client reads
#endif
    char* buf;
    int64_t len, pos, cap;
    int64_t deadline;   // ms; 0 = none
    bool timeout, eof, failed;
    int err;
    char tls_err[512];  // TLS record error text, when the failure was not an errno
} VRtRd;

static bool vrt_rd_fill(VRtRd* r) {
    if (r->pos > 0 && r->pos == r->len) { r->pos = 0; r->len = 0; }
    if (r->len == r->cap) {
        if (r->pos > 0) {
            memmove(r->buf, r->buf + r->pos, (size_t)(r->len - r->pos));
            r->len -= r->pos;
            r->pos = 0;
        } else {
            r->cap = r->cap ? r->cap * 2 : 8192;
            r->buf = (char*)realloc(r->buf, (size_t)r->cap);
            if (!r->buf) vrt_die("out of memory");
        }
    }
#ifdef VRT_HAVE_OPENSSL
    if (r->ssl) {
        ssize_t got = 0;
        int se = 0;
        VRtBuf te = {0};
        int rc = vrt_tls_read_some(r->ssl, r->fd, r->deadline, r->buf + r->len, r->cap - r->len, &got, &se, &te);
        if (rc == 1) { r->len += got; return true; }
        if (rc == 0) r->eof = true;
        else if (rc == -1) { r->timeout = true; r->failed = true; }
        else if (rc == -2) { r->err = se; r->failed = true; }
        else {
            r->failed = true;
            if (te.p) snprintf(r->tls_err, sizeof r->tls_err, "%s", te.p);
        }
        vrt_buf_free(&te);
        return false;
    }
#endif
    if (r->deadline > 0) {
        int w = vrt_wait_fd(r->fd, POLLIN, r->deadline);
        if (w == 0) { r->timeout = true; r->failed = true; return false; }
    }
    ssize_t n;
    do { n = recv(r->fd, r->buf + r->len, (size_t)(r->cap - r->len), 0); } while (n < 0 && errno == EINTR);
    if (n == 0) { r->eof = true; return false; }
    if (n < 0) { r->err = errno; r->failed = true; return false; }
    r->len += n;
    return true;
}

// Reads one line (without CRLF) into out; false at EOF/error or when max exceeded.
static bool vrt_rd_line(VRtRd* r, VRtBuf* out, int64_t max, bool* too_long) {
    out->n = 0;
    if (too_long) *too_long = false;
    for (;;) {
        char* nl = r->pos < r->len ? memchr(r->buf + r->pos, '\n', (size_t)(r->len - r->pos)) : NULL;
        if (nl) {
            int64_t take = nl - (r->buf + r->pos);
            vrt_buf_add(out, r->buf + r->pos, take);
            r->pos += take + 1;
            if (out->n > 0 && out->p[out->n - 1] == '\r') out->n--;
            if (out->p) out->p[out->n] = 0;
            return true;
        }
        vrt_buf_add(out, r->buf + r->pos, r->len - r->pos);
        r->pos = r->len;
        if (max > 0 && out->n > max) { if (too_long) *too_long = true; return false; }
        if (!vrt_rd_fill(r)) return false;
    }
}

static bool vrt_rd_exact(VRtRd* r, VRtBuf* out, int64_t n) {
    while (n > 0) {
        if (r->pos == r->len && !vrt_rd_fill(r)) return false;
        int64_t take = r->len - r->pos;
        if (take > n) take = n;
        vrt_buf_add(out, r->buf + r->pos, take);
        r->pos += take;
        n -= take;
    }
    return true;
}

static bool vrt_parse_hex(const char* s, int64_t n, int64_t* v) {
    int64_t x = 0;
    if (n == 0) return false;
    for (int64_t i = 0; i < n; i++) {
        char c = s[i];
        int d;
        if (c >= '0' && c <= '9') d = c - '0';
        else if (c >= 'a' && c <= 'f') d = c - 'a' + 10;
        else if (c >= 'A' && c <= 'F') d = c - 'A' + 10;
        else return false;
        if (x > ((int64_t)1 << 58)) return false;
        x = x * 16 + d;
    }
    *v = x;
    return true;
}

// Reads a chunked body; returns 0 ok, 1 malformed, 2 I/O error, 3 too large.
static int vrt_rd_chunked(VRtRd* r, VRtBuf* out, int64_t limit) {
    VRtBuf line = {0};
    int rc = 0;
    for (;;) {
        if (!vrt_rd_line(r, &line, 4096, NULL)) { rc = r->eof ? 1 : 2; break; }
        int64_t ln = line.n;
        char* semi = line.p ? memchr(line.p, ';', (size_t)ln) : NULL;
        if (semi) ln = semi - line.p;
        while (ln > 0 && (line.p[ln - 1] == ' ' || line.p[ln - 1] == '\t')) ln--;
        int64_t sz = 0;
        if (!vrt_parse_hex(line.p ? line.p : "", ln, &sz)) { rc = 1; break; }
        if (sz == 0) {
            // trailers until the empty line
            for (;;) {
                if (!vrt_rd_line(r, &line, 1 << 20, NULL)) { rc = r->eof ? 1 : 2; break; }
                if (line.n == 0) break;
            }
            break;
        }
        if (out->n + sz > limit) { rc = 3; break; }
        if (!vrt_rd_exact(r, out, sz)) { rc = r->eof ? 1 : 2; break; }
        if (!vrt_rd_line(r, &line, 16, NULL) || line.n != 0) { rc = 1; break; }
    }
    vrt_buf_free(&line);
    return rc;
}

// Reads header lines until the empty line. Returns 0 ok, 1 malformed, 2 I/O, 3 too large.
static int vrt_rd_headers(VRtRd* r, VRtHdrs* h, int64_t max) {
    VRtBuf line = {0};
    int64_t total = 0;
    int rc = 0;
    for (;;) {
        bool too_long = false;
        if (!vrt_rd_line(r, &line, max, &too_long)) { rc = too_long ? 3 : (r->eof ? 1 : 2); break; }
        total += line.n + 2;
        if (total > max) { rc = 3; break; }
        if (line.n == 0) break;
        if (line.p[0] == ' ' || line.p[0] == '\t') {
            // obsolete line folding: continuation of the previous value
            if (h->n == 0) { rc = 1; break; }
            int64_t s = 0;
            while (s < line.n && (line.p[s] == ' ' || line.p[s] == '\t')) s++;
            VRtBuf nv = {0};
            vrt_buf_str(&nv, h->v[h->n - 1]);
            vrt_buf_add(&nv, " ", 1);
            vrt_buf_add(&nv, line.p + s, line.n - s);
            free(h->v[h->n - 1]);
            h->v[h->n - 1] = nv.p ? nv.p : strdup("");
            continue;
        }
        char* colon = memchr(line.p, ':', (size_t)line.n);
        if (colon == NULL) { rc = 1; break; }
        bool ok = false;
        char* key = vrt_canon_key(line.p, colon - line.p, &ok);
        if (!ok) { free(key); rc = 1; break; }
        const char* v = colon + 1;
        int64_t vn = line.n - (colon + 1 - line.p);
        while (vn > 0 && (*v == ' ' || *v == '\t')) { v++; vn--; }
        while (vn > 0 && (v[vn - 1] == ' ' || v[vn - 1] == '\t')) vn--;
        vrt_hdrs_add(h, key, (int64_t)strlen(key), v, vn);
        free(key);
    }
    vrt_buf_free(&line);
    return rc;
}

// ---- HTTP: content sniffing (net/http DetectContentType) ----
typedef struct { int kind; const char* pat; const char* mask; int n; bool skipws; const char* ct; } VRtSniff;
#define VRT_HTML(p) {0, p, NULL, (int)sizeof(p) - 1, true, "text/html; charset=utf-8"}
#define VRT_EXACT(p, c) {2, p, NULL, (int)sizeof(p) - 1, false, c}
#define VRT_MASK(p, m, s, c) {1, p, m, (int)sizeof(p) - 1, s, c}
static const VRtSniff vrt_sniffs[] = {
    VRT_HTML("<!DOCTYPE HTML"), VRT_HTML("<HTML"), VRT_HTML("<HEAD"), VRT_HTML("<SCRIPT"), VRT_HTML("<IFRAME"),
    VRT_HTML("<H1"), VRT_HTML("<DIV"), VRT_HTML("<FONT"), VRT_HTML("<TABLE"), VRT_HTML("<A"), VRT_HTML("<STYLE"),
    VRT_HTML("<TITLE"), VRT_HTML("<B"), VRT_HTML("<BODY"), VRT_HTML("<BR"), VRT_HTML("<P"), VRT_HTML("<!--"),
    VRT_MASK("<?xml", "\xFF\xFF\xFF\xFF\xFF", true, "text/xml; charset=utf-8"),
    VRT_EXACT("%PDF-", "application/pdf"),
    VRT_EXACT("%!PS-Adobe-", "application/postscript"),
    VRT_MASK("\xFE\xFF\x00\x00", "\xFF\xFF\x00\x00", false, "text/plain; charset=utf-16be"),
    VRT_MASK("\xFF\xFE\x00\x00", "\xFF\xFF\x00\x00", false, "text/plain; charset=utf-16le"),
    VRT_MASK("\xEF\xBB\xBF\x00", "\xFF\xFF\xFF\x00", false, "text/plain; charset=utf-8"),
    VRT_EXACT("\x00\x00\x01\x00", "image/x-icon"),
    VRT_EXACT("\x00\x00\x02\x00", "image/x-icon"),
    VRT_EXACT("BM", "image/bmp"),
    VRT_EXACT("GIF87a", "image/gif"),
    VRT_EXACT("GIF89a", "image/gif"),
    VRT_MASK("RIFF\x00\x00\x00\x00WEBPVP", "\xFF\xFF\xFF\xFF\x00\x00\x00\x00\xFF\xFF\xFF\xFF\xFF\xFF", false, "image/webp"),
    VRT_EXACT("\x89PNG\x0D\x0A\x1A\x0A", "image/png"),
    VRT_EXACT("\xFF\xD8\xFF", "image/jpeg"),
    VRT_MASK("FORM\x00\x00\x00\x00" "AIFF", "\xFF\xFF\xFF\xFF\x00\x00\x00\x00\xFF\xFF\xFF\xFF", false, "audio/aiff"),
    VRT_MASK("ID3", "\xFF\xFF\xFF", false, "audio/mpeg"),
    VRT_MASK("OggS\x00", "\xFF\xFF\xFF\xFF\xFF", false, "application/ogg"),
    VRT_MASK("MThd\x00\x00\x00\x06", "\xFF\xFF\xFF\xFF\xFF\xFF\xFF\xFF", false, "audio/midi"),
    VRT_MASK("RIFF\x00\x00\x00\x00" "AVI ", "\xFF\xFF\xFF\xFF\x00\x00\x00\x00\xFF\xFF\xFF\xFF", false, "video/avi"),
    VRT_MASK("RIFF\x00\x00\x00\x00WAVE", "\xFF\xFF\xFF\xFF\x00\x00\x00\x00\xFF\xFF\xFF\xFF", false, "audio/wave"),
    {3, NULL, NULL, 0, false, "video/mp4"},
    VRT_EXACT("\x1A\x45\xDF\xA3", "video/webm"),
    VRT_MASK("\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00LP",
             "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xFF\xFF", false, "application/vnd.ms-fontobject"),
    VRT_EXACT("\x00\x01\x00\x00", "font/ttf"),
    VRT_EXACT("OTTO", "font/otf"),
    VRT_EXACT("ttcf", "font/collection"),
    VRT_EXACT("wOFF", "font/woff"),
    VRT_EXACT("wOF2", "font/woff2"),
    VRT_EXACT("\x1F\x8B\x08", "application/x-gzip"),
    VRT_EXACT("PK\x03\x04", "application/zip"),
    VRT_EXACT("Rar!\x1A\x07\x00", "application/x-rar-compressed"),
    VRT_EXACT("Rar!\x1A\x07\x01\x00", "application/x-rar-compressed"),
    VRT_EXACT("\x00\x61\x73\x6D", "application/wasm"),
};

static const char* vrt_detect_content_type(const unsigned char* d, int64_t n) {
    if (n > 512) n = 512;
    int64_t ws = 0;
    while (ws < n && (d[ws] == '\t' || d[ws] == '\n' || d[ws] == '\x0c' || d[ws] == '\r' || d[ws] == ' ')) ws++;
    for (size_t i = 0; i < sizeof(vrt_sniffs) / sizeof(vrt_sniffs[0]); i++) {
        const VRtSniff* s = &vrt_sniffs[i];
        if (s->kind == 0) {
            const unsigned char* x = d + ws;
            int64_t xn = n - ws;
            if (xn < s->n + 1) continue;
            bool ok = true;
            for (int k = 0; k < s->n && ok; k++) {
                unsigned char b = (unsigned char)s->pat[k], db = x[k];
                if (b >= 'A' && b <= 'Z') db &= 0xDF;
                if (b != db) ok = false;
            }
            if (!ok || !(x[s->n] == ' ' || x[s->n] == '>')) continue;
            return s->ct;
        } else if (s->kind == 1) {
            const unsigned char* x = s->skipws ? d + ws : d;
            int64_t xn = s->skipws ? n - ws : n;
            if (xn < s->n) continue;
            bool ok = true;
            for (int k = 0; k < s->n && ok; k++) if ((x[k] & (unsigned char)s->mask[k]) != (unsigned char)s->pat[k]) ok = false;
            if (ok) return s->ct;
        } else if (s->kind == 2) {
            if (n >= s->n && memcmp(d, s->pat, (size_t)s->n) == 0) return s->ct;
        } else {
            if (n < 12) continue;
            int64_t box = ((int64_t)d[0] << 24) | ((int64_t)d[1] << 16) | ((int64_t)d[2] << 8) | d[3];
            if (n < box || box % 4 != 0) continue;
            if (memcmp(d + 4, "ftyp", 4) != 0) continue;
            for (int64_t st = 8; st < box; st += 4) {
                if (st == 12) continue;
                if (memcmp(d + st, "mp4", 3) == 0) return s->ct;
            }
        }
    }
    for (int64_t i = ws; i < n; i++) {
        unsigned char b = d[i];
        if (b <= 0x08 || b == 0x0B || (b >= 0x0E && b <= 0x1A) || (b >= 0x1C && b <= 0x1F)) return "application/octet-stream";
    }
    return "text/plain; charset=utf-8";
}

//@@VRT_STATUS_TEXT@@

static void vrt_http_date(char* out, size_t n) {
    static const char* days[] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
    static const char* mons[] = {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"};
    time_t t = time(NULL);
    struct tm g;
    gmtime_r(&t, &g);
    snprintf(out, n, "%s, %02d %s %04d %02d:%02d:%02d GMT", days[g.tm_wday], g.tm_mday, mons[g.tm_mon], g.tm_year + 1900, g.tm_hour, g.tm_min, g.tm_sec);
}

// ---- gzip (RFC 1951/1952) decoder for transparent Accept-Encoding: gzip ----
typedef struct {
    const unsigned char* in;
    int64_t inlen, incnt;
    uint32_t bitbuf;
    int bitcnt;
    VRtBuf* out;
    int64_t limit;
    jmp_buf env;
} VRtInf;
typedef struct { short count[16]; short symbol[288]; } VRtHuff;

static int vrt_inf_bits(VRtInf* s, int need) {
    uint64_t val = s->bitbuf;
    while (s->bitcnt < need) {
        if (s->incnt == s->inlen) longjmp(s->env, 1);
        val |= (uint64_t)s->in[s->incnt++] << s->bitcnt;
        s->bitcnt += 8;
    }
    s->bitbuf = (uint32_t)(val >> need);
    s->bitcnt -= need;
    return (int)(val & ((1ULL << need) - 1));
}
static void vrt_inf_out(VRtInf* s, const void* p, int64_t n) {
    if (s->out->n + n > s->limit) longjmp(s->env, 3);
    vrt_buf_add(s->out, p, n);
}
static int vrt_inf_decode(VRtInf* s, const VRtHuff* h) {
    int code = 0, first = 0, index = 0;
    for (int len = 1; len <= 15; len++) {
        code |= vrt_inf_bits(s, 1);
        int count = h->count[len];
        if (code - count < first) return h->symbol[index + (code - first)];
        index += count;
        first += count;
        first <<= 1;
        code <<= 1;
    }
    return -10;
}
static int vrt_inf_construct(VRtHuff* h, const short* length, int n) {
    short offs[16];
    for (int len = 0; len <= 15; len++) h->count[len] = 0;
    for (int sym = 0; sym < n; sym++) h->count[length[sym]]++;
    if (h->count[0] == n) return 0;
    int left = 1;
    for (int len = 1; len <= 15; len++) {
        left <<= 1;
        left -= h->count[len];
        if (left < 0) return left;
    }
    offs[1] = 0;
    for (int len = 1; len < 15; len++) offs[len + 1] = (short)(offs[len] + h->count[len]);
    for (int sym = 0; sym < n; sym++) if (length[sym] != 0) h->symbol[offs[length[sym]]++] = (short)sym;
    return left;
}
static int vrt_inf_codes(VRtInf* s, const VRtHuff* lencode, const VRtHuff* distcode) {
    static const short lens[29] = {3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258};
    static const short lext[29] = {0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0};
    static const short dists[30] = {1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577};
    static const short dext[30] = {0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13};
    int sym;
    do {
        sym = vrt_inf_decode(s, lencode);
        if (sym < 0) return sym;
        if (sym < 256) {
            unsigned char c = (unsigned char)sym;
            vrt_inf_out(s, &c, 1);
        } else if (sym > 256) {
            sym -= 257;
            if (sym >= 29) return -10;
            int len = lens[sym] + vrt_inf_bits(s, lext[sym]);
            int dsym = vrt_inf_decode(s, distcode);
            if (dsym < 0 || dsym >= 30) return -10;
            int64_t dist = dists[dsym] + vrt_inf_bits(s, dext[dsym]);
            if (dist > s->out->n) return -11;
            for (int k = 0; k < len; k++) {
                char c = s->out->p[s->out->n - dist];
                vrt_inf_out(s, &c, 1);
            }
        }
    } while (sym != 256);
    return 0;
}

static int vrt_inf_stored(VRtInf* s) {
    s->bitbuf = 0;
    s->bitcnt = 0;
    if (s->incnt + 4 > s->inlen) longjmp(s->env, 1);
    unsigned len = s->in[s->incnt] | ((unsigned)s->in[s->incnt + 1] << 8);
    unsigned nlen = s->in[s->incnt + 2] | ((unsigned)s->in[s->incnt + 3] << 8);
    s->incnt += 4;
    if (len != (~nlen & 0xffff)) return -2;
    if (s->incnt + len > s->inlen) longjmp(s->env, 1);
    vrt_inf_out(s, s->in + s->incnt, len);
    s->incnt += len;
    return 0;
}
static int vrt_inf_fixed(VRtInf* s) {
    static VRtHuff lencode, distcode;
    static int built = 0;
    static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
    pthread_mutex_lock(&mu);
    if (!built) {
        short lengths[288];
        int sym = 0;
        for (; sym < 144; sym++) lengths[sym] = 8;
        for (; sym < 256; sym++) lengths[sym] = 9;
        for (; sym < 280; sym++) lengths[sym] = 7;
        for (; sym < 288; sym++) lengths[sym] = 8;
        vrt_inf_construct(&lencode, lengths, 288);
        for (sym = 0; sym < 30; sym++) lengths[sym] = 5;
        vrt_inf_construct(&distcode, lengths, 30);
        built = 1;
    }
    pthread_mutex_unlock(&mu);
    return vrt_inf_codes(s, &lencode, &distcode);
}
static int vrt_inf_dynamic(VRtInf* s) {
    static const short order[19] = {16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15};
    short lengths[320];
    VRtHuff lencode, distcode;
    int nlen = vrt_inf_bits(s, 5) + 257;
    int ndist = vrt_inf_bits(s, 5) + 1;
    int ncode = vrt_inf_bits(s, 4) + 4;
    if (nlen > 286 || ndist > 30) return -3;
    int index;
    for (index = 0; index < ncode; index++) lengths[order[index]] = (short)vrt_inf_bits(s, 3);
    for (; index < 19; index++) lengths[order[index]] = 0;
    if (vrt_inf_construct(&lencode, lengths, 19) != 0) return -4;
    index = 0;
    while (index < nlen + ndist) {
        int symbol = vrt_inf_decode(s, &lencode);
        if (symbol < 0) return symbol;
        if (symbol < 16) {
            lengths[index++] = (short)symbol;
        } else {
            int len = 0;
            if (symbol == 16) {
                if (index == 0) return -5;
                len = lengths[index - 1];
                symbol = 3 + vrt_inf_bits(s, 2);
            } else if (symbol == 17) {
                symbol = 3 + vrt_inf_bits(s, 3);
            } else {
                symbol = 11 + vrt_inf_bits(s, 7);
            }
            if (index + symbol > nlen + ndist) return -6;
            while (symbol--) lengths[index++] = (short)len;
        }
    }
    if (lengths[256] == 0) return -9;
    int err = vrt_inf_construct(&lencode, lengths, nlen);
    if (err < 0 || (err > 0 && nlen - lencode.count[0] != 1)) return -7;
    err = vrt_inf_construct(&distcode, lengths + nlen, ndist);
    if (err < 0 || (err > 0 && ndist - distcode.count[0] != 1)) return -8;
    return vrt_inf_codes(s, &lencode, &distcode);
}

// Decompresses a gzip stream (possibly several members). 0 ok, 1 corrupt, 3 too large.
static int vrt_gunzip(const unsigned char* in, int64_t n, VRtBuf* out, int64_t limit) {
    int64_t pos = 0;
    bool first = true;
    while (pos < n || first) {
        if (n - pos < 10 || in[pos] != 0x1f || in[pos + 1] != 0x8b || in[pos + 2] != 8) return 1;
        int flg = in[pos + 3];
        int64_t p = pos + 10;
        if (flg & 4) {
            if (p + 2 > n) return 1;
            p += 2 + (in[p] | (in[p + 1] << 8));
        }
        if (flg & 8) { while (p < n && in[p]) p++; p++; }
        if (flg & 16) { while (p < n && in[p]) p++; p++; }
        if (flg & 2) p += 2;
        if (p > n) return 1;
        VRtInf s;
        memset(&s, 0, sizeof s);
        s.in = in + p;
        s.inlen = n - p;
        s.out = out;
        s.limit = limit;
        int64_t start = out->n;
        int jr = setjmp(s.env);
        if (jr != 0) return jr == 3 ? 3 : 1;
        int last;
        do {
            last = vrt_inf_bits(&s, 1);
            int type = vrt_inf_bits(&s, 2);
            int err = type == 0 ? vrt_inf_stored(&s) : type == 1 ? vrt_inf_fixed(&s) : type == 2 ? vrt_inf_dynamic(&s) : -1;
            if (err != 0) return 1;
        } while (!last);
        p += s.incnt;
        if (p + 8 > n) return 1;
        // CRC-32 and ISIZE trailer
        uint32_t crc = 0xffffffffu;
        for (int64_t i = start; i < out->n; i++) {
            crc ^= (unsigned char)out->p[i];
            for (int k = 0; k < 8; k++) crc = (crc >> 1) ^ (0xEDB88320u & (0u - (crc & 1u)));
        }
        crc = ~crc;
        uint32_t want = (uint32_t)in[p] | ((uint32_t)in[p + 1] << 8) | ((uint32_t)in[p + 2] << 16) | ((uint32_t)in[p + 3] << 24);
        uint32_t isz = (uint32_t)in[p + 4] | ((uint32_t)in[p + 5] << 8) | ((uint32_t)in[p + 6] << 16) | ((uint32_t)in[p + 7] << 24);
        if (crc != want || isz != (uint32_t)(out->n - start)) return 1;
        pos = p + 8;
        first = false;
    }
    return 0;
}

// ---- HTTP: Vanta-visible objects ----
typedef struct VHttpReq {
    VStr method, path, body;
    int64_t nh;
    VStr* hk;
    VStr* hv;
} VHttpReq;
// kind: 0 = http.response value, 1 = plain text handler result, 2 = none.
typedef struct VHttpResp {
    int64_t status;
    VStr body;
    VStr proto;  // response protocol ("HTTP/1.1"); empty for http.response(...)
    int64_t nh;
    VStr* hk;
    VStr* hv;
    int kind;
} VHttpResp;
typedef struct { VHttpResp* (*fn)(void*, VHttpReq*); void* env; } VHttpHandler;

#define VRT_HTTP_MAX_BODY ((int64_t)64 << 20)

static VStr* vrt_arena_strs(int64_t n) {
    return (VStr*)v_arena_alloc_raw(&v_str_arena, (size_t)(n > 0 ? n : 1) * sizeof(VStr));
}

// http.response(status, body[, headers]): keys/values come from a Vanta map.
static VHttpResp* v_http_response(int64_t status, VStr body, int64_t nh, VStr* hk, VStr* hv) {
    VHttpResp* r = (VHttpResp*)v_arena_alloc_raw(&v_str_arena, sizeof(VHttpResp));
    r->status = status;
    r->body = body;
    r->proto = v_str_lit("", 0);
    r->nh = nh;
    r->hk = hk;
    r->hv = hv;
    r->kind = 0;
    return r;
}
static VHttpResp* v_http_resp_text(VStr body) {
    VHttpResp* r = v_http_response(200, body, 0, NULL, NULL);
    r->kind = 1;
    return r;
}
static VHttpResp* v_http_resp_none(void) {
    VHttpResp* r = v_http_response(200, v_str_lit("", 0), 0, NULL, NULL);
    r->kind = 2;
    return r;
}

static VRtHdrs vrt_hdrs_from_pairs(int64_t n, const VStr* k, const VStr* v, bool canon) {
    VRtHdrs h = {0};
    for (int64_t i = 0; i < n; i++) {
        if (canon) {
            char* ck = vrt_canon_key(k[i].data, k[i].len, NULL);
            char* cv = vrt_cstr(v[i]);
            vrt_hdrs_set(&h, ck, cv);
            free(ck);
            free(cv);
        } else {
            vrt_hdrs_add(&h, k[i].data, k[i].len, v[i].data, v[i].len);
        }
    }
    return h;
}

// Arena copy of headers, first value per key (Go: hdrs[k] = vs[0]).
static void vrt_hdrs_to_arena(const VRtHdrs* h, int64_t* nh, VStr** hk, VStr** hv) {
    VStr* ks = vrt_arena_strs(h->n);
    VStr* vs = vrt_arena_strs(h->n);
    int64_t m = 0;
    for (int64_t i = 0; i < h->n; i++) {
        bool dup = false;
        for (int64_t j = 0; j < i && !dup; j++) if (strcmp(h->k[j], h->k[i]) == 0) dup = true;
        if (dup) continue;
        ks[m] = vrt_arena_str(h->k[i], (int64_t)strlen(h->k[i]));
        vs[m] = vrt_arena_str(h->v[i], (int64_t)strlen(h->v[i]));
        m++;
    }
    *nh = m;
    *hk = ks;
    *hv = vs;
}

// ---- HTTP server ----
typedef struct VRtSrvConn {
    int fd;
    struct VRtSrvConn* next;
    struct VRtSrvConn* prev;
} VRtSrvConn;

typedef struct VHttpServer {
    int lfd;
    int wake[2];
    char addr[128];
    VHttpHandler handler;
    pthread_mutex_t mu;          // guards conns, inflight, closed
    pthread_cond_t cv;
    pthread_mutex_t handler_mu;  // serializes handlers per server
    VRtSrvConn* conns;
    int64_t inflight;
    int64_t threads;
    bool closed;
} VHttpServer;

typedef struct { VHttpServer* s; VRtSrvConn* c; } VRtConnArg;

static void vrt_srv_write_raw(int fd, const char* s) { vrt_send_all(fd, s, (int64_t)strlen(s)); }

static void vrt_srv_bad_request(int fd, const char* public_err) {
    VRtBuf b = {0};
    vrt_buf_fmt(&b, "HTTP/1.1 %s\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n%s", public_err, public_err);
    vrt_send_all(fd, b.p, b.n);
    vrt_buf_free(&b);
}

static int vrt_unhex(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

// url.PathUnescape-style decoding of a request path; false on a bad escape.
static bool vrt_path_unescape(const char* s, int64_t n, VRtBuf* out) {
    for (int64_t i = 0; i < n; i++) {
        if (s[i] == '%') {
            if (i + 2 >= n) return false;
            int a = vrt_unhex(s[i + 1]), b = vrt_unhex(s[i + 2]);
            if (a < 0 || b < 0) return false;
            char c = (char)(a * 16 + b);
            vrt_buf_add(out, &c, 1);
            i += 2;
        } else {
            vrt_buf_add(out, &s[i], 1);
        }
    }
    if (!out->p) vrt_buf_add(out, "", 0);
    return true;
}

// path.Clean
static void vrt_path_clean(const char* p, int64_t n, VRtBuf* out) {
    if (n == 0) { vrt_buf_add(out, ".", 1); return; }
    bool rooted = p[0] == '/';
    char* buf = (char*)malloc((size_t)n + 2);
    if (!buf) vrt_die("out of memory");
    int64_t w = 0, r = 0, dotdot = 0;
    if (rooted) { buf[w++] = '/'; r = 1; dotdot = 1; }
    while (r < n) {
        if (p[r] == '/') {
            r++;
        } else if (p[r] == '.' && (r + 1 == n || p[r + 1] == '/')) {
            r++;
        } else if (p[r] == '.' && p[r + 1] == '.' && (r + 2 == n || p[r + 2] == '/')) {
            r += 2;
            if (w > dotdot) {
                w--;
                while (w > dotdot && buf[w] != '/') w--;
            } else if (!rooted) {
                if (w > 0) buf[w++] = '/';
                buf[w++] = '.';
                buf[w++] = '.';
                dotdot = w;
            }
        } else {
            if ((rooted && w != 1) || (!rooted && w != 0)) buf[w++] = '/';
            for (; r < n && p[r] != '/'; r++) buf[w++] = p[r];
        }
    }
    if (w == 0) buf[w++] = '.';
    vrt_buf_add(out, buf, w);
    free(buf);
}

// net/http cleanPath: canonical rooted path, trailing slash kept.
static void vrt_clean_path(const char* p, int64_t n, VRtBuf* out) {
    if (n == 0) { vrt_buf_add(out, "/", 1); return; }
    VRtBuf tmp = {0};
    if (p[0] != '/') vrt_buf_add(&tmp, "/", 1);
    vrt_buf_add(&tmp, p, n);
    VRtBuf np = {0};
    vrt_path_clean(tmp.p, tmp.n, &np);
    if (p[n - 1] == '/' && !(np.n == 1 && np.p[0] == '/')) {
        if (tmp.n == np.n + 1 && memcmp(tmp.p, np.p, (size_t)np.n) == 0) {
            vrt_buf_add(out, tmp.p, tmp.n);
            vrt_buf_free(&tmp);
            vrt_buf_free(&np);
            return;
        }
        vrt_buf_add(&np, "/", 1);
    }
    vrt_buf_add(out, np.p, np.n);
    vrt_buf_free(&tmp);
    vrt_buf_free(&np);
}

// url shouldEscape(c, encodePath) == false
static bool vrt_path_char_ok(unsigned char c) {
    if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) return true;
    switch (c) {
    case '-': case '_': case '.': case '~': case '$': case '&': case '+': case ',': case '/':
    case ':': case ';': case '=': case '@':
        return true;
    }
    return false;
}
static void vrt_path_escape(const char* s, int64_t n, VRtBuf* out) {
    static const char hex[] = "0123456789ABCDEF";
    for (int64_t i = 0; i < n; i++) {
        unsigned char c = (unsigned char)s[i];
        if (vrt_path_char_ok(c)) vrt_buf_add(out, &s[i], 1);
        else {
            char e[3] = {'%', hex[c >> 4], hex[c & 15]};
            vrt_buf_add(out, e, 3);
        }
    }
}

// Serializes the handler result as Go's ResponseWriter would; returns false
// if the connection must be closed without a response (invalid status).
static bool vrt_srv_build_response(VRtBuf* out, VHttpResp* r, const char* method, bool keep_alive, bool http10, bool* close_after) {
    VRtHdrs h = {0};
    int64_t status = 200;
    const char* body = "";
    int64_t blen = 0;
    if (r == NULL || r->kind == 2) {
        // w.WriteHeader(200), no body
    } else if (r->kind == 1) {
        vrt_hdrs_set(&h, "Content-Type", "text/plain; charset=utf-8");
        body = r->body.data;
        blen = r->body.len;
    } else {
        for (int64_t i = 0; i < r->nh; i++) {
            char* ck = vrt_canon_key(r->hk[i].data, r->hk[i].len, NULL);
            char* cv = vrt_cstr(r->hv[i]);
            vrt_hdrs_set(&h, ck, cv);
            free(ck);
            free(cv);
        }
        status = r->status == 0 ? 200 : r->status;
        body = r->body.data;
        blen = r->body.len;
    }
    if (status < 100 || status > 999) { vrt_hdrs_free(&h); return false; }
    if (status >= 100 && status <= 199 && status != 101) {
        // informational header, then the real response defaults to 200
        vrt_buf_fmt(out, "HTTP/1.1 %03d %s\r\n", (int)status, vrt_status_text((int)status)[0] ? vrt_status_text((int)status) : "");
        vrt_hdrs_write(out, &h, NULL);
        vrt_buf_add(out, "\r\n", 2);
        status = 200;
    }
    bool body_allowed = !(status == 204 || status == 304 || (status >= 100 && status <= 199));
    bool is_head = strcmp(method, "HEAD") == 0;
    const char* text = vrt_status_text((int)status);
    if (text[0]) vrt_buf_fmt(out, "HTTP/1.1 %03d %s\r\n", (int)status, text);
    else vrt_buf_fmt(out, "HTTP/1.1 %03d status code %d\r\n", (int)status, (int)status);
    bool have_ct = vrt_hdrs_find(&h, "Content-Type") >= 0;
    bool have_cl = vrt_hdrs_find(&h, "Content-Length") >= 0;
    bool have_date = vrt_hdrs_find(&h, "Date") >= 0;
    const char* te = vrt_hdrs_get(&h, "Transfer-Encoding");
    bool has_te = te != NULL;
    bool chunked = false;
    char cl[32] = "";
    if (!body_allowed) {
        blen = 0;
    } else if (!have_cl && !has_te) {
        if (blen <= 2048) {
            snprintf(cl, sizeof cl, "%lld", (long long)blen);
        } else if (!http10) {
            chunked = true;
        } else {
            *close_after = true;
        }
    }
    if (is_head && !have_cl && body_allowed && blen <= 2048 && blen == 0) cl[0] = 0;
    char ct[64] = "";
    if (!have_ct && !has_te && body_allowed && blen > 0) {
        snprintf(ct, sizeof ct, "%s", vrt_detect_content_type((const unsigned char*)body, blen));
    }
    // Go removes a handler's Content-Length / Transfer-Encoding conflict silently; keep it simple.
    const char* conn = NULL;
    if (*close_after || !keep_alive) {
        if (!vrt_hdrs_get(&h, "Connection")) conn = "close";
        *close_after = true;
    } else if (http10) {
        conn = "keep-alive";
    }
    const char* excl[] = {NULL};
    vrt_hdrs_write(out, &h, excl);
    if (!have_date) {
        char d[64];
        vrt_http_date(d, sizeof d);
        vrt_buf_fmt(out, "Date: %s\r\n", d);
    }
    if (cl[0]) vrt_buf_fmt(out, "Content-Length: %s\r\n", cl);
    if (ct[0]) vrt_buf_fmt(out, "Content-Type: %s\r\n", ct);
    if (conn) vrt_buf_fmt(out, "Connection: %s\r\n", conn);
    if (chunked) vrt_buf_str(out, "Transfer-Encoding: chunked\r\n");
    vrt_buf_add(out, "\r\n", 2);
    if (body_allowed && !is_head && blen > 0) {
        if (chunked) {
            vrt_buf_fmt(out, "%llx\r\n", (long long)blen);
            vrt_buf_add(out, body, blen);
            vrt_buf_add(out, "\r\n", 2);
        } else {
            vrt_buf_add(out, body, blen);
        }
    }
    if (chunked && !is_head) vrt_buf_str(out, "0\r\n\r\n");
    vrt_hdrs_free(&h);
    return true;
}

static bool vrt_ieq(const char* a, const char* b) { return strcasecmp(a, b) == 0; }
static bool vrt_header_has_token(const char* v, const char* tok) {
    if (!v) return false;
    size_t tl = strlen(tok);
    const char* p = v;
    while (*p) {
        while (*p == ' ' || *p == '\t' || *p == ',') p++;
        const char* s = p;
        while (*p && *p != ',') p++;
        const char* e = p;
        while (e > s && (e[-1] == ' ' || e[-1] == '\t')) e--;
        if ((size_t)(e - s) == tl && strncasecmp(s, tok, tl) == 0) return true;
    }
    return false;
}

// Runs the Vanta handler under the per-server mutex and the GIL. The result
// is serialized into heap memory before the locks are released.
static int vrt_srv_call(VHttpServer* s, const char* method, const char* path, VRtHdrs* h, VRtBuf* body,
                        bool keep_alive, bool http10, VRtBuf* out, bool* close_after) {
    pthread_mutex_lock(&s->handler_mu);
    pthread_mutex_lock(&vrt_gil_mu);
    vrt_gil_held = true;
    VHttpReq* rq = (VHttpReq*)v_arena_alloc_raw(&v_str_arena, sizeof(VHttpReq));
    rq->method = vrt_arena_str(method, (int64_t)strlen(method));
    rq->path = vrt_arena_str(path, (int64_t)strlen(path));
    rq->body = vrt_arena_str(body->p ? body->p : "", body->n);
    vrt_hdrs_to_arena(h, &rq->nh, &rq->hk, &rq->hv);
    VTry frame;
    frame.prev = vrt_try_top;
    frame.call_depth = vrt_call_depth;
    int ok;
    if (setjmp(frame.jb) == 0) {
        vrt_try_top = &frame;
        VHttpResp* r = s->handler.fn(s->handler.env, rq);
        vrt_try_top = frame.prev;
        ok = vrt_srv_build_response(out, r, method, keep_alive, http10, close_after) ? 1 : 0;
    } else {
        VHttpResp er;
        memset(&er, 0, sizeof er);
        er.status = 500;
        er.body = v_exc_msg;
        ok = vrt_srv_build_response(out, &er, method, keep_alive, http10, close_after) ? 1 : 0;
    }
    fflush(stdout);
    vrt_gil_held = false;
    pthread_mutex_unlock(&vrt_gil_mu);
    pthread_mutex_unlock(&s->handler_mu);
    return ok;
}

static void vrt_srv_conn_done(VHttpServer* s, VRtSrvConn* c) {
    pthread_mutex_lock(&s->mu);
    if (c->prev) c->prev->next = c->next;
    else s->conns = c->next;
    if (c->next) c->next->prev = c->prev;
    close(c->fd);
    free(c);
    s->threads--;
    pthread_cond_broadcast(&s->cv);
    pthread_mutex_unlock(&s->mu);
}

static void* vrt_srv_conn_main(void* argp) {
    VRtConnArg* arg = (VRtConnArg*)argp;
    VHttpServer* s = arg->s;
    VRtSrvConn* c = arg->c;
    free(arg);
    VRtRd rd;
    memset(&rd, 0, sizeof rd);
    rd.fd = c->fd;
    VRtBuf line = {0};
    for (;;) {
        // wait for the first byte of the next request, then allow 10s for the header
        rd.deadline = 0;
        if (rd.pos == rd.len && !vrt_rd_fill(&rd)) break;
        rd.deadline = vrt_now_ms() + 10000;
        bool too_long = false;
        if (!vrt_rd_line(&rd, &line, 1 << 20, &too_long)) {
            if (too_long) vrt_srv_bad_request(c->fd, "431 Request Header Fields Too Large");
            break;
        }
        if (line.n == 0) continue;  // Go skips leading blank lines? it rejects; be lenient
        char* sp1 = memchr(line.p, ' ', (size_t)line.n);
        char* sp2 = sp1 ? memchr(sp1 + 1, ' ', (size_t)(line.n - (sp1 + 1 - line.p))) : NULL;
        if (!sp1 || !sp2) { vrt_srv_bad_request(c->fd, "400 Bad Request"); break; }
        char* method = strndup(line.p, (size_t)(sp1 - line.p));
        char* uri = strndup(sp1 + 1, (size_t)(sp2 - sp1 - 1));
        char* proto = strndup(sp2 + 1, (size_t)(line.n - (sp2 + 1 - line.p)));
        bool http10 = strcmp(proto, "HTTP/1.0") == 0;
        bool bad = !(http10 || strcmp(proto, "HTTP/1.1") == 0);
        if (strcmp(proto, "HTTP/2.0") == 0 || strncmp(proto, "HTTP/2", 6) == 0) bad = true;
        for (char* q = method; *q && !bad; q++) if (!vrt_tchar((unsigned char)*q)) bad = true;
        if (method[0] == 0 || uri[0] == 0) bad = true;
        VRtHdrs h = {0};
        int hr = bad ? 1 : vrt_rd_headers(&rd, &h, 1 << 20);
        VRtBuf path = {0}, body = {0}, out = {0};
        bool keep_alive = false, close_after = false, stop = false;
        if (bad || hr == 1) {
            vrt_srv_bad_request(c->fd, "400 Bad Request");
            stop = true;
        } else if (hr == 3) {
            vrt_srv_bad_request(c->fd, "431 Request Header Fields Too Large");
            stop = true;
        } else if (hr == 2) {
            stop = true;
        }
        const char* host = stop ? NULL : vrt_hdrs_get(&h, "Host");
        if (!stop && !http10 && host == NULL) {
            vrt_srv_bad_request(c->fd, "400 Bad Request: missing required Host header");
            stop = true;
        }
        // request target -> path (and raw query for redirects)
        const char* query = NULL;
        char* rawpath = NULL;
        if (!stop) {
            const char* u = uri;
            if (strcmp(u, "*") == 0) {
                rawpath = strdup("*");
            } else {
                if (u[0] != '/') {
                    const char* ss = strstr(u, "://");
                    if (ss) {
                        const char* pp = strchr(ss + 3, '/');
                        u = pp ? pp : "";
                    } else {
                        vrt_srv_bad_request(c->fd, "400 Bad Request");
                        stop = true;
                    }
                }
                if (!stop) {
                    const char* qm = strchr(u, '?');
                    rawpath = qm ? strndup(u, (size_t)(qm - u)) : strdup(u);
                    query = qm ? qm + 1 : NULL;
                    char* hash = strchr(rawpath, '#');
                    if (hash) *hash = 0;
                    if (!vrt_path_unescape(rawpath, (int64_t)strlen(rawpath), &path)) {
                        vrt_srv_bad_request(c->fd, "400 Bad Request");
                        stop = true;
                    }
                }
            }
        }
        if (!stop) {
            const char* conn_h = vrt_hdrs_get(&h, "Connection");
            keep_alive = http10 ? vrt_header_has_token(conn_h, "keep-alive") : !vrt_header_has_token(conn_h, "close");
            vrt_hdrs_del(&h, "Host");
            if (vrt_hdrs_get(&h, "Pragma") && strcmp(vrt_hdrs_get(&h, "Pragma"), "no-cache") == 0 && !vrt_hdrs_get(&h, "Cache-Control"))
                vrt_hdrs_set(&h, "Cache-Control", "no-cache");
            const char* te = vrt_hdrs_get(&h, "Transfer-Encoding");
            const char* clh = vrt_hdrs_get(&h, "Content-Length");
            bool is_chunked = !http10 && te && vrt_ieq(te, "chunked");
            if (te && !is_chunked && !http10) {
                vrt_srv_bad_request(c->fd, "501 Not Implemented");
                stop = true;
            }
            int64_t clen = 0;
            if (!stop && !is_chunked && clh) {
                int64_t x = 0;
                bool okn = clh[0] != 0;
                for (const char* q = clh; *q; q++) {
                    if (*q < '0' || *q > '9' || x > ((int64_t)1 << 50)) { okn = false; break; }
                    x = x * 10 + (*q - '0');
                }
                if (!okn) { vrt_srv_bad_request(c->fd, "400 Bad Request"); stop = true; }
                clen = x;
            }
            if (!stop) {
                if (is_chunked) vrt_hdrs_del(&h, "Transfer-Encoding");
                if (is_chunked) vrt_hdrs_del(&h, "Content-Length");
                const char* exp = vrt_hdrs_get(&h, "Expect");
                rd.deadline = 0;
                if (!http10 && exp && vrt_ieq(exp, "100-continue") && (is_chunked || clen > 0) && clen <= VRT_HTTP_MAX_BODY)
                    vrt_srv_write_raw(c->fd, "HTTP/1.1 100 Continue\r\n\r\n");
                bool too_big = false;
                if (is_chunked) {
                    int cr = vrt_rd_chunked(&rd, &body, VRT_HTTP_MAX_BODY);
                    if (cr == 3) too_big = true;
                    else if (cr != 0) keep_alive = false;
                } else if (clen > VRT_HTTP_MAX_BODY) {
                    too_big = true;
                } else if (clen > 0) {
                    if (!vrt_rd_exact(&rd, &body, clen)) keep_alive = false;
                }
                if (too_big) {
                    char d[64];
                    vrt_http_date(d, sizeof d);
                    vrt_buf_fmt(&out, "HTTP/1.1 413 Request Entity Too Large\r\nContent-Type: text/plain; charset=utf-8\r\n"
                                      "X-Content-Type-Options: nosniff\r\nDate: %s\r\nContent-Length: 23\r\nConnection: close\r\n\r\n"
                                      "request body too large\n", d);
                    vrt_send_all(c->fd, out.p, out.n);
                    stop = true;
                }
            }
        }
        if (!stop) {
            // ServeMux: redirect non-canonical paths
            VRtBuf clean = {0};
            const char* p = path.p ? path.p : "";
            bool redirected = false;
            if (strcmp(method, "CONNECT") != 0 && strcmp(p, "*") != 0) {
                vrt_clean_path(p, path.n, &clean);
                if (clean.n != path.n || memcmp(clean.p, p, (size_t)path.n) != 0) {
                    VRtBuf loc = {0};
                    vrt_path_escape(clean.p, clean.n, &loc);
                    if (query) { vrt_buf_add(&loc, "?", 1); vrt_buf_str(&loc, query); }
                    VHttpResp rr;
                    memset(&rr, 0, sizeof rr);
                    rr.status = 301;
                    VStr hk[2], hv[2];
                    hk[0] = v_str_lit("Location", 8);
                    hv[0] = v_str_lit(loc.p, loc.n);
                    rr.nh = 1;
                    VRtBuf rb = {0};
                    if (strcmp(method, "GET") == 0 || strcmp(method, "HEAD") == 0) {
                        hk[1] = v_str_lit("Content-Type", 12);
                        hv[1] = v_str_lit("text/html; charset=utf-8", 24);
                        rr.nh = 2;
                        vrt_buf_str(&rb, "<a href=\"");
                        // htmlEscape
                        for (int64_t i = 0; i < loc.n; i++) {
                            switch (loc.p[i]) {
                            case '<': vrt_buf_str(&rb, "&lt;"); break;
                            case '>': vrt_buf_str(&rb, "&gt;"); break;
                            case '&': vrt_buf_str(&rb, "&amp;"); break;
                            case '"': vrt_buf_str(&rb, "&#34;"); break;
                            case '\'': vrt_buf_str(&rb, "&#39;"); break;
                            default: vrt_buf_add(&rb, &loc.p[i], 1);
                            }
                        }
                        vrt_buf_str(&rb, "\">Moved Permanently</a>.\n\n");
                    }
                    rr.hk = hk;
                    rr.hv = hv;
                    rr.body = v_str_lit(rb.p ? rb.p : "", rb.n);
                    vrt_srv_build_response(&out, &rr, method, keep_alive, http10, &close_after);
                    vrt_send_all(c->fd, out.p, out.n);
                    vrt_buf_free(&rb);
                    vrt_buf_free(&loc);
                    redirected = true;
                }
            }
            vrt_buf_free(&clean);
            if (!redirected) {
                pthread_mutex_lock(&s->mu);
                bool closed = s->closed;
                if (!closed) s->inflight++;
                pthread_mutex_unlock(&s->mu);
                if (closed) {
                    stop = true;
                } else {
                    int ok = vrt_srv_call(s, method, path.p ? path.p : "", &h, &body, keep_alive, http10, &out, &close_after);
                    pthread_mutex_lock(&s->mu);
                    s->inflight--;
                    pthread_cond_broadcast(&s->cv);
                    pthread_mutex_unlock(&s->mu);
                    if (!ok) stop = true;
                    else if (vrt_send_all(c->fd, out.p, out.n) != 0) stop = true;
                }
            }
            if (close_after || !keep_alive) stop = true;
        }
        free(method);
        free(uri);
        free(proto);
        free(rawpath);
        vrt_hdrs_free(&h);
        vrt_buf_free(&path);
        vrt_buf_free(&body);
        vrt_buf_free(&out);
        if (stop) break;
    }
    vrt_buf_free(&line);
    free(rd.buf);
    vrt_srv_conn_done(s, c);
    return NULL;
}

static void* vrt_srv_accept_main(void* argp) {
    VHttpServer* s = (VHttpServer*)argp;
    for (;;) {
        struct pollfd pf[2] = {{s->lfd, POLLIN, 0}, {s->wake[0], POLLIN, 0}};
        int r = poll(pf, 2, -1);
        if (r < 0) {
            if (errno == EINTR) continue;
            break;
        }
        if (pf[1].revents) break;
        if (!(pf[0].revents & POLLIN)) {
            if (pf[0].revents) break;
            continue;
        }
        int fd = accept(s->lfd, NULL, NULL);
        if (fd < 0) {
            if (errno == EINTR || errno == ECONNABORTED || errno == EAGAIN || errno == EWOULDBLOCK) continue;
            if (errno == EMFILE || errno == ENFILE) { struct timespec ts = {0, 5000000}; nanosleep(&ts, NULL); continue; }
            break;
        }
        fcntl(fd, F_SETFD, FD_CLOEXEC);
        vrt_ignore_sigpipe(fd);
        int one = 1;
        setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &one, sizeof one);
        VRtSrvConn* c = (VRtSrvConn*)calloc(1, sizeof(VRtSrvConn));
        VRtConnArg* a = (VRtConnArg*)malloc(sizeof(VRtConnArg));
        if (!c || !a) vrt_die("out of memory");
        c->fd = fd;
        a->s = s;
        a->c = c;
        pthread_mutex_lock(&s->mu);
        if (s->closed) {
            pthread_mutex_unlock(&s->mu);
            close(fd);
            free(c);
            free(a);
            break;
        }
        c->next = s->conns;
        if (s->conns) s->conns->prev = c;
        s->conns = c;
        s->threads++;
        pthread_mutex_unlock(&s->mu);
        pthread_t th;
        pthread_attr_t at;
        pthread_attr_init(&at);
        pthread_attr_setdetachstate(&at, PTHREAD_CREATE_DETACHED);
        pthread_attr_setstacksize(&at, 8u << 20);
        if (pthread_create(&th, &at, vrt_srv_conn_main, a) != 0) {
            pthread_attr_destroy(&at);
            free(a);
            vrt_srv_conn_done(s, c);
            continue;
        }
        pthread_attr_destroy(&at);
    }
    pthread_mutex_lock(&s->mu);
    s->threads--;
    pthread_cond_broadcast(&s->cv);
    pthread_mutex_unlock(&s->mu);
    return NULL;
}

static VHttpServer* v_http_listen(VStr addr, VHttpHandler handler) {
#ifdef VRT_SANDBOX_NO_NET
    vrt_rt_error("sandbox: network access denied");
#endif
    char* a = vrt_cstr(addr);
    VRtBuf err = {0};
    VHttpServer* s = (VHttpServer*)calloc(1, sizeof(VHttpServer));
    if (!s) vrt_die("out of memory");
    s->lfd = vrt_listen_fd(a, &err, s->addr, sizeof s->addr);
    free(a);
    if (s->lfd < 0) {
        free(s);
        VRtBuf m = {0};
        vrt_buf_str(&m, "http.listen: ");
        vrt_buf_add(&m, err.p, err.n);
        vrt_buf_free(&err);
        vrt_raise_buf(&m);
    }
    if (pipe(s->wake) != 0) vrt_die("http.listen: pipe failed");
    fcntl(s->wake[0], F_SETFD, FD_CLOEXEC);
    fcntl(s->wake[1], F_SETFD, FD_CLOEXEC);
    s->handler = handler;
    pthread_mutex_init(&s->mu, NULL);
    pthread_cond_init(&s->cv, NULL);
    pthread_mutex_init(&s->handler_mu, NULL);
    vrt_gil_activate();
    s->threads = 1;
    pthread_t th;
    if (pthread_create(&th, NULL, vrt_srv_accept_main, s) != 0) vrt_die("http.listen: cannot start thread");
    pthread_detach(th);
    return s;
}

static VStr v_http_server_addr(VHttpServer* s) { return vrt_arena_str(s->addr, (int64_t)strlen(s->addr)); }

// srv.Close() then wait for in-flight handlers (they run while we release the GIL).
static void v_http_server_close(VHttpServer* s) {
    bool had = vrt_gil_release();
    pthread_mutex_lock(&s->mu);
    if (!s->closed) {
        s->closed = true;
        if (write(s->wake[1], "x", 1) < 0) { /* ignore */ }
        for (VRtSrvConn* c = s->conns; c; c = c->next) shutdown(c->fd, SHUT_RDWR);
    }
    while (s->inflight > 0) pthread_cond_wait(&s->cv, &s->mu);
    // wait (briefly) for the accept thread so the listening socket can be closed safely
    while (s->threads > 0) {
        struct timespec ts;
        clock_gettime(CLOCK_REALTIME, &ts);
        ts.tv_nsec += 50 * 1000000;
        if (ts.tv_nsec >= 1000000000) { ts.tv_sec++; ts.tv_nsec -= 1000000000; }
        if (pthread_cond_timedwait(&s->cv, &s->mu, &ts) != 0) break;
    }
    if (s->lfd >= 0) { close(s->lfd); s->lfd = -1; }
    pthread_mutex_unlock(&s->mu);
    vrt_gil_reacquire(had);
}

// ---- HTTP client ----
typedef struct {
    char* scheme;
    char* host;      // host[:port] as written
    char* hostname;
    char* port;
    char* path;      // raw path (escaped form)
    char* query;     // without '?', NULL if none
    char* frag;      // without '#', NULL if none
} VRtURL;

static void vrt_url_free(VRtURL* u) {
    free(u->scheme); free(u->host); free(u->hostname); free(u->port); free(u->path); free(u->query); free(u->frag);
    memset(u, 0, sizeof *u);
}

static bool vrt_valid_encoded(const char* s) {
    for (const char* p = s; *p; p++) {
        unsigned char c = (unsigned char)*p;
        if (c == '!' || c == '$' || c == '&' || c == '\'' || c == '(' || c == ')' || c == '*' || c == '+' || c == ',' ||
            c == ';' || c == '=' || c == ':' || c == '@' || c == '[' || c == ']') continue;
        if (c == '%') continue;
        if (!vrt_path_char_ok(c)) return false;
    }
    return true;
}

// Minimal url.Parse for http(s) URLs; on error fills err with Go's message
// (without the leading "parse \"url\": ").
static bool vrt_url_parse(const char* raw, VRtURL* u, VRtBuf* err) {
    memset(u, 0, sizeof *u);
    for (const char* p = raw; *p; p++) {
        if ((unsigned char)*p < 0x20 || *p == 0x7f) { vrt_buf_str(err, "net/url: invalid control character in URL"); return false; }
    }
    const char* rest = raw;
    const char* hash = strchr(raw, '#');
    size_t rn = hash ? (size_t)(hash - raw) : strlen(raw);
    char* work = strndup(raw, rn);
    rest = work;
    if (hash) u->frag = strdup(hash + 1);
    // scheme
    const char* c = rest;
    size_t i = 0;
    for (; c[i]; i++) {
        char ch = c[i];
        if ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) continue;
        if ((ch >= '0' && ch <= '9') || ch == '+' || ch == '-' || ch == '.') {
            if (i == 0) { i = 0; break; }
            continue;
        }
        if (ch == ':') {
            if (i == 0) { vrt_buf_str(err, "missing protocol scheme"); free(work); return false; }
            break;
        }
        i = 0;
        break;
    }
    if (c[i] == ':' && i > 0) {
        u->scheme = strndup(c, i);
        for (char* q = u->scheme; *q; q++) if (*q >= 'A' && *q <= 'Z') *q = (char)(*q + 32);
        rest = c + i + 1;
    } else {
        u->scheme = strdup("");
    }
    const char* qm = strchr(rest, '?');
    char* beforeq = qm ? strndup(rest, (size_t)(qm - rest)) : strdup(rest);
    if (qm) u->query = strdup(qm + 1);
    const char* r2 = beforeq;
    if (strncmp(r2, "//", 2) == 0 && u->scheme[0] != 0) {
        const char* auth = r2 + 2;
        const char* sl = strchr(auth, '/');
        size_t an = sl ? (size_t)(sl - auth) : strlen(auth);
        char* authority = strndup(auth, an);
        char* at = strrchr(authority, '@');
        const char* hostpart = at ? at + 1 : authority;
        u->host = strdup(hostpart);
        // split host:port
        const char* colon = NULL;
        if (hostpart[0] == '[') {
            const char* rb = strchr(hostpart, ']');
            if (!rb) { vrt_buf_str(err, "missing ']' in host"); free(authority); free(beforeq); free(work); return false; }
            u->hostname = strndup(hostpart + 1, (size_t)(rb - hostpart - 1));
            if (rb[1] == ':') colon = rb + 1;
            else if (rb[1] != 0) { vrt_buf_fmt(err, "invalid port %s after host", rb + 1); free(authority); free(beforeq); free(work); return false; }
        } else {
            colon = strrchr(hostpart, ':');
            u->hostname = colon ? strndup(hostpart, (size_t)(colon - hostpart)) : strdup(hostpart);
        }
        if (colon) {
            for (const char* q = colon + 1; *q; q++) {
                if (*q < '0' || *q > '9') {
                    vrt_buf_fmt(err, "invalid port \"%s\" after host", colon);
                    free(authority); free(beforeq); free(work);
                    return false;
                }
            }
            u->port = strdup(colon + 1);
        }
        free(authority);
        r2 = sl ? beforeq + 2 + an : "";
    } else {
        u->host = strdup("");
        u->hostname = strdup("");
    }
    // path: check escapes, keep a valid encoding, else re-escape
    VRtBuf dec = {0};
    if (!vrt_path_unescape(r2, (int64_t)strlen(r2), &dec)) {
        // find the bad escape for the message
        const char* pc = strchr(r2, '%');
        while (pc && vrt_unhex(pc[1]) >= 0 && vrt_unhex(pc[2]) >= 0) pc = strchr(pc + 3, '%');
        char bad[4] = {0};
        if (pc) strncpy(bad, pc, 3);
        vrt_buf_fmt(err, "invalid URL escape \"%s\"", bad);
        vrt_buf_free(&dec);
        free(beforeq);
        free(work);
        return false;
    }
    if (vrt_valid_encoded(r2)) {
        u->path = strdup(r2);
    } else {
        VRtBuf esc = {0};
        vrt_path_escape(dec.p, dec.n, &esc);
        u->path = esc.p ? esc.p : strdup("");
    }
    vrt_buf_free(&dec);
    free(beforeq);
    free(work);
    return true;
}

// url.URL.String() for error messages.
static char* vrt_url_string(const VRtURL* u) {
    VRtBuf b = {0};
    if (u->scheme[0]) { vrt_buf_str(&b, u->scheme); vrt_buf_add(&b, ":", 1); }
    if (u->scheme[0] || u->host[0]) {
        if (u->host[0] || u->path[0]) vrt_buf_add(&b, "//", 2);
        vrt_buf_str(&b, u->host);
    }
    if (u->path[0] && u->path[0] != '/' && u->host[0]) vrt_buf_add(&b, "/", 1);
    if (b.n == 0) {
        const char* sl = strchr(u->path, '/');
        const char* co = strchr(u->path, ':');
        if (co && (!sl || co < sl)) vrt_buf_add(&b, "./", 2);
    }
    vrt_buf_str(&b, u->path);
    if (u->query && u->query[0]) { vrt_buf_add(&b, "?", 1); vrt_buf_str(&b, u->query); }
    if (u->frag && u->frag[0]) { vrt_buf_add(&b, "#", 1); vrt_buf_str(&b, u->frag); }
    return b.p ? b.p : strdup("");
}

// Resolve a Location reference against the current URL (RFC 3986, enough for redirects).
static char* vrt_url_resolve(const char* base, const char* ref) {
    VRtBuf b = {0};
    const char* p = ref;
    bool has_scheme = false;
    for (const char* q = ref; *q; q++) {
        if (*q == ':') { has_scheme = q != ref; break; }
        if (!((*q >= 'a' && *q <= 'z') || (*q >= 'A' && *q <= 'Z') || (q != ref && ((*q >= '0' && *q <= '9') || *q == '+' || *q == '-' || *q == '.')))) break;
    }
    if (has_scheme) return strdup(ref);
    VRtURL bu;
    VRtBuf e = {0};
    vrt_url_parse(base, &bu, &e);
    vrt_buf_free(&e);
    if (strncmp(p, "//", 2) == 0) {
        vrt_buf_fmt(&b, "%s:%s", bu.scheme, ref);
    } else if (p[0] == '/') {
        vrt_buf_fmt(&b, "%s://%s", bu.scheme, bu.host);
        VRtBuf cl = {0};
        const char* qm = strchr(p, '?');
        size_t pn = qm ? (size_t)(qm - p) : strlen(p);
        vrt_path_clean(p, (int64_t)pn, &cl);
        vrt_buf_add(&b, cl.p, cl.n);
        if (pn > 1 && p[pn - 1] == '/' && !(cl.n == 1)) vrt_buf_add(&b, "/", 1);
        if (qm) vrt_buf_str(&b, qm);
        vrt_buf_free(&cl);
    } else if (p[0] == '?') {
        vrt_buf_fmt(&b, "%s://%s%s%s", bu.scheme, bu.host, bu.path[0] ? bu.path : "", p);
    } else if (p[0] == 0) {
        vrt_buf_fmt(&b, "%s://%s%s%s%s", bu.scheme, bu.host, bu.path, bu.query ? "?" : "", bu.query ? bu.query : "");
    } else {
        vrt_buf_fmt(&b, "%s://%s", bu.scheme, bu.host);
        const char* bp = bu.path[0] ? bu.path : "/";
        const char* last = strrchr(bp, '/');
        VRtBuf joined = {0};
        vrt_buf_add(&joined, bp, last - bp + 1);
        const char* qm = strchr(p, '?');
        size_t pn = qm ? (size_t)(qm - p) : strlen(p);
        vrt_buf_add(&joined, p, (int64_t)pn);
        VRtBuf cl = {0};
        vrt_path_clean(joined.p, joined.n, &cl);
        vrt_buf_add(&b, cl.p, cl.n);
        bool trail = (pn > 0 && p[pn - 1] == '/') || (pn >= 2 && strncmp(p + pn - 2, "/.", 2) == 0) || (pn >= 3 && strncmp(p + pn - 3, "/..", 3) == 0) ||
                     (pn == 1 && p[0] == '.') || (pn == 2 && strncmp(p, "..", 2) == 0);
        if (trail && !(cl.n == 1 && cl.p[0] == '/')) vrt_buf_add(&b, "/", 1);
        if (qm) vrt_buf_str(&b, qm);
        vrt_buf_free(&cl);
        vrt_buf_free(&joined);
    }
    vrt_url_free(&bu);
    return b.p ? b.p : strdup("");
}

typedef struct {
    int status;
    char proto[16];  // status-line protocol token, e.g. "HTTP/1.1"
    VRtHdrs h;
    VRtBuf body;
} VRtResp;

// One request/response exchange. Returns 0 ok, else fills err (Go text after the Get "url": prefix),
// with *body_err set when the failure happened while reading the body.
static int vrt_http_exchange(const VRtURL* u, const char* method, const char* body, int64_t blen, bool has_body,
                             const VRtHdrs* uh, int64_t deadline, VRtResp* resp, VRtBuf* err, bool* body_err) {
    *body_err = false;
    char addr[600];
    bool is_tls = strcmp(u->scheme, "https") == 0;
    const char* port = u->port && u->port[0] ? u->port : (is_tls ? "443" : "80");
    if (strchr(u->hostname, ':')) snprintf(addr, sizeof addr, "[%s]:%s", u->hostname, port);
    else snprintf(addr, sizeof addr, "%s:%s", u->hostname, port);
    bool to = false;
    VRtBuf derr = {0};
    int fd = vrt_dial_fd(addr, deadline, &derr, &to);
    if (fd < 0) {
        if (to) vrt_buf_str(err, "context deadline exceeded (Client.Timeout exceeded while awaiting headers)");
        else vrt_buf_add(err, derr.p, derr.n);
        vrt_buf_free(&derr);
        return 1;
    }
#ifdef VRT_HAVE_OPENSSL
    SSL* ssl = NULL;
    if (is_tls) {
        bool tto = false;
        ssl = vrt_tls_handshake(fd, u->hostname, addr, deadline, err, &tto);
        if (!ssl) {
            if (tto) {
                vrt_buf_free(err);
                vrt_buf_str(err, "context deadline exceeded (Client.Timeout exceeded while awaiting headers)");
            }
            close(fd);
            return 1;
        }
    }
#else
    (void)is_tls;
#endif
    VRtBuf rq = {0};
    vrt_buf_fmt(&rq, "%s %s%s%s%s HTTP/1.1\r\nHost: %s\r\n", method, u->path[0] ? "" : "/", u->path, u->query ? "?" : "", u->query ? u->query : "", u->host);
    const char* ua = vrt_hdrs_get(uh, "User-Agent");
    if (!ua) vrt_buf_str(&rq, "User-Agent: Go-http-client/1.1\r\n");
    else if (ua[0]) vrt_buf_fmt(&rq, "User-Agent: %s\r\n", ua);
    if (has_body) vrt_buf_fmt(&rq, "Content-Length: %lld\r\n", (long long)blen);
    const char* excl[] = {"Host", "User-Agent", "Content-Length", "Transfer-Encoding", "Trailer", NULL};
    vrt_hdrs_write(&rq, uh, excl);
    bool gz = vrt_hdrs_get(uh, "Accept-Encoding") == NULL && vrt_hdrs_get(uh, "Range") == NULL && strcmp(method, "HEAD") != 0;
    if (gz) vrt_buf_str(&rq, "Accept-Encoding: gzip\r\n");
    vrt_buf_add(&rq, "\r\n", 2);
    if (has_body) vrt_buf_add(&rq, body, blen);
    int se;
#ifdef VRT_HAVE_OPENSSL
    se = ssl ? vrt_tls_write_all(ssl, rq.p, rq.n) : vrt_send_all(fd, rq.p, rq.n);
#else
    se = vrt_send_all(fd, rq.p, rq.n);
#endif
    vrt_buf_free(&rq);
    (void)se;  // a failed write surfaces as a read error below, like Go
    VRtRd rd;
    memset(&rd, 0, sizeof rd);
    rd.fd = fd;
#ifdef VRT_HAVE_OPENSSL
    rd.ssl = ssl;
#endif
    rd.deadline = deadline;
    VRtBuf line = {0};
    int rc = 0;
    for (;;) {
        if (!vrt_rd_line(&rd, &line, 1 << 20, NULL)) {
            if (rd.timeout) vrt_buf_str(err, "context deadline exceeded (Client.Timeout exceeded while awaiting headers)");
            else if (rd.eof && line.n == 0) vrt_buf_str(err, "EOF");
            else if (rd.eof) vrt_buf_str(err, "unexpected EOF");
            else if (rd.tls_err[0]) { vrt_buf_fmt(err, "read tcp ->%s: ", addr); vrt_buf_str(err, rd.tls_err); }
            else { vrt_buf_fmt(err, "read tcp ->%s: read: ", addr); vrt_buf_errno(err, rd.err); }
            rc = 1;
            break;
        }
        // "HTTP/1.1 200 OK"
        bool okl = line.n >= 12 && strncmp(line.p, "HTTP/", 5) == 0;
        char* sp = okl ? memchr(line.p, ' ', (size_t)line.n) : NULL;
        int code = 0;
        if (sp && line.n - (sp + 1 - line.p) >= 3) {
            for (int k = 1; k <= 3; k++) {
                if (sp[k] < '0' || sp[k] > '9') okl = false;
                else code = code * 10 + (sp[k] - '0');
            }
            if (line.n - (sp + 1 - line.p) > 3 && sp[4] != ' ') okl = false;
        } else {
            okl = false;
        }
        if (!okl) {
            vrt_buf_str(err, "net/http: HTTP/1.x transport connection broken: malformed HTTP response \"");
            // Go %q of the line
            for (int64_t k = 0; k < line.n; k++) {
                unsigned char ch = (unsigned char)line.p[k];
                if (ch == '"' || ch == '\\') vrt_buf_fmt(err, "\\%c", ch);
                else if (ch < 0x20 || ch == 0x7f) vrt_buf_fmt(err, "\\x%02x", ch);
                else vrt_buf_add(err, &line.p[k], 1);
            }
            vrt_buf_str(err, "\"");
            rc = 1;
            break;
        }
        VRtHdrs h = {0};
        int hr = vrt_rd_headers(&rd, &h, 10 << 20);
        if (hr != 0) {
            vrt_hdrs_free(&h);
            if (rd.timeout) vrt_buf_str(err, "context deadline exceeded (Client.Timeout exceeded while awaiting headers)");
            else if (hr == 1 && rd.eof) vrt_buf_str(err, "unexpected EOF");
            else vrt_buf_str(err, "net/http: HTTP/1.x transport connection broken: malformed MIME header line");
            rc = 1;
            break;
        }
        if (code >= 100 && code <= 199 && code != 101) { vrt_hdrs_free(&h); continue; }
        resp->status = code;
        {
            int64_t tn = sp - line.p;
            if (tn >= (int64_t)sizeof resp->proto) tn = (int64_t)sizeof resp->proto - 1;
            memcpy(resp->proto, line.p, (size_t)tn);
            resp->proto[tn] = 0;
        }
        bool no_body = strcmp(method, "HEAD") == 0 || code == 204 || code == 304 || (code >= 100 && code <= 199);
        const char* te = vrt_hdrs_get(&h, "Transfer-Encoding");
        bool chunked = te && vrt_ieq(te, "chunked");
        if (te) vrt_hdrs_del(&h, "Transfer-Encoding");
        if (chunked) vrt_hdrs_del(&h, "Content-Length");
        const char* clh = vrt_hdrs_get(&h, "Content-Length");
        int64_t clen = -1;
        if (clh) {
            int64_t x = 0;
            bool okn = clh[0] != 0;
            for (const char* q = clh; *q; q++) {
                if (*q < '0' || *q > '9' || x > ((int64_t)1 << 50)) { okn = false; break; }
                x = x * 10 + (*q - '0');
            }
            if (!okn) {
                vrt_hdrs_free(&h);
                vrt_buf_fmt(err, "net/http: HTTP/1.x transport connection broken: bad Content-Length \"%s\"", clh);
                rc = 1;
                break;
            }
            clen = x;
        }
        rd.timeout = false;
        int berr = 0;
        if (!no_body) {
            if (chunked) {
                int cr = vrt_rd_chunked(&rd, &resp->body, VRT_HTTP_MAX_BODY + 1);
                if (cr == 3) berr = 3;
                else if (cr == 1) berr = 1;
                else if (cr == 2) berr = rd.timeout ? 4 : 2;
            } else if (clen >= 0) {
                if (clen > VRT_HTTP_MAX_BODY) {
                    if (!vrt_rd_exact(&rd, &resp->body, VRT_HTTP_MAX_BODY + 1)) berr = rd.timeout ? 4 : 1;
                    else berr = 3;
                } else if (!vrt_rd_exact(&rd, &resp->body, clen)) {
                    berr = rd.timeout ? 4 : (rd.eof ? 1 : 2);
                }
            } else {
                for (;;) {
                    if (rd.pos < rd.len) {
                        vrt_buf_add(&resp->body, rd.buf + rd.pos, rd.len - rd.pos);
                        rd.pos = rd.len;
                    }
                    if (resp->body.n > VRT_HTTP_MAX_BODY) { berr = 3; break; }
                    if (!vrt_rd_fill(&rd)) {
                        if (rd.timeout) berr = 4;
                        else if (!rd.eof) berr = 2;
                        break;
                    }
                }
            }
        }
        if (berr == 0 && gz && !no_body) {
            const char* ce = vrt_hdrs_get(&h, "Content-Encoding");
            if (ce && vrt_ieq(ce, "gzip")) {
                VRtBuf plain = {0};
                int gr = resp->body.n == 0 ? 1 : vrt_gunzip((const unsigned char*)resp->body.p, resp->body.n, &plain, VRT_HTTP_MAX_BODY + 1);
                vrt_hdrs_del(&h, "Content-Encoding");
                vrt_hdrs_del(&h, "Content-Length");
                vrt_buf_free(&resp->body);
                resp->body = plain;
                if (gr == 3) berr = 3;
                else if (gr != 0) berr = 5;
            }
        }
        resp->h = h;
        if (berr == 3) {
            // caller reports the size limit
            resp->body.n = VRT_HTTP_MAX_BODY + 1;
        } else if (berr != 0) {
            *body_err = true;
            if (berr == 4) vrt_buf_str(err, "context deadline exceeded (Client.Timeout or context cancellation while reading body)");
            else if (berr == 5) vrt_buf_str(err, "gzip: invalid header");
            else if (berr == 1) vrt_buf_str(err, "unexpected EOF");
            else if (rd.tls_err[0]) { vrt_buf_str(err, rd.tls_err); }
            else { vrt_buf_str(err, "read: "); vrt_buf_errno(err, rd.err); }
            rc = 1;
        }
        break;
    }
    vrt_buf_free(&line);
    free(rd.buf);
#ifdef VRT_HAVE_OPENSSL
    if (ssl) {
        SSL_set_quiet_shutdown(ssl, 1);
        SSL_free(ssl);
    }
#endif
    close(fd);
    return rc;
}

static VHttpResp* vrt_http_do(const char* method0, VStr url, VStr body, int64_t nh, const VStr* hk, const VStr* hv) {
#ifdef VRT_SANDBOX_NO_NET
    vrt_rt_error("sandbox: network access denied");
#endif
    char* cur = vrt_cstr(url);
    char method[16];
    snprintf(method, sizeof method, "%s", method0);
    const char* op = strcmp(method0, "POST") == 0 ? "Post" : "Get";
    VRtHdrs uh = vrt_hdrs_from_pairs(nh, hk, hv, true);
    bool user_ref = vrt_hdrs_get(&uh, "Referer") != NULL;
    char* bodyc = (char*)malloc((size_t)body.len + 1);
    if (!bodyc) vrt_die("out of memory");
    if (body.len) memcpy(bodyc, body.data, (size_t)body.len);
    int64_t blen = body.len;
    bool has_body = strcmp(method0, "POST") == 0;
    VRtBuf err = {0};
    int kind = 0;  // 0 ok, 1 "http: ...", 2 "http request failed: ...", 3 reading body, 4 too large
    VRtResp resp;
    memset(&resp, 0, sizeof resp);
    bool had = vrt_gil_release();
    int64_t deadline = vrt_now_ms() + 30000;
    char* first_host = NULL;
    int redirects = 0;
    for (;;) {
        VRtURL u;
        VRtBuf perr = {0};
        if (!vrt_url_parse(cur, &u, &perr)) {
            if (redirects == 0) {
                vrt_buf_fmt(&err, "parse \"%s\": ", cur);
                vrt_buf_add(&err, perr.p, perr.n);
                kind = 1;
            } else {
                vrt_buf_fmt(&err, "%s \"%s\": parse \"%s\": ", op, cur, cur);
                vrt_buf_add(&err, perr.p, perr.n);
                kind = 2;
            }
            vrt_buf_free(&perr);
            break;
        }
        if (!first_host) first_host = strdup(u.host);
        char* shown = vrt_url_string(&u);
        free(cur);
        cur = shown;
        if (strcmp(u.scheme, "http") != 0 && strcmp(u.scheme, "https") != 0) {
            vrt_buf_fmt(&err, "%s \"%s\": unsupported protocol scheme \"%s\"", op, cur, u.scheme);
            kind = 2;
            vrt_url_free(&u);
            break;
        }
#ifndef VRT_HAVE_OPENSSL
        if (strcmp(u.scheme, "https") == 0) {
            vrt_buf_fmt(&err, "%s \"%s\": https is not supported by the --opt backend (TLS unavailable)", op, cur);
            kind = 2;
            vrt_url_free(&u);
            break;
        }
#endif
        if (u.host[0] == 0) {
            vrt_buf_fmt(&err, "%s \"%s\": http: no Host in request URL", op, cur);
            kind = 2;
            vrt_url_free(&u);
            break;
        }
        if (strcmp(first_host, u.host) != 0) {
            vrt_hdrs_del(&uh, "Authorization");
            vrt_hdrs_del(&uh, "Www-Authenticate");
            vrt_hdrs_del(&uh, "Cookie");
            vrt_hdrs_del(&uh, "Cookie2");
        }
        VRtBuf xerr = {0};
        bool body_err = false;
        vrt_hdrs_free(&resp.h);
        vrt_buf_free(&resp.body);
        memset(&resp, 0, sizeof resp);
        int rc = vrt_http_exchange(&u, method, bodyc, blen, has_body, &uh, deadline, &resp, &xerr, &body_err);
        vrt_url_free(&u);
        if (rc != 0) {
            if (body_err) {
                vrt_buf_str(&err, "");
                vrt_buf_add(&err, xerr.p, xerr.n);
                kind = 3;
            } else {
                vrt_buf_fmt(&err, "%s \"%s\": ", op, cur);
                vrt_buf_add(&err, xerr.p, xerr.n);
                kind = 2;
            }
            vrt_buf_free(&xerr);
            break;
        }
        vrt_buf_free(&xerr);
        if (resp.body.n > VRT_HTTP_MAX_BODY) { kind = 4; break; }
        int st = resp.status;
        const char* loc = vrt_hdrs_get(&resp.h, "Location");
        if ((st == 301 || st == 302 || st == 303 || st == 307 || st == 308) && loc) {
            char* next = vrt_url_resolve(cur, loc);
            if (st == 301 || st == 302 || st == 303) {
                if (strcmp(method, "GET") != 0 && strcmp(method, "HEAD") != 0) snprintf(method, sizeof method, "GET");
                has_body = false;
                blen = 0;
            }
            redirects++;
            if (redirects >= 11) {
                // Go reports the Location value itself here
                vrt_buf_fmt(&err, "%s \"%s\": stopped after 10 redirects", op, loc);
                free(next);
                kind = 2;
                break;
            }
            // Go sets Referer to the previous URL unless the caller chose one
            if (!user_ref) vrt_hdrs_set(&uh, "Referer", cur);
            free(cur);
            cur = next;
            continue;
        }
        break;
    }
    vrt_gil_reacquire(had);
    free(first_host);
    free(cur);
    free(bodyc);
    vrt_hdrs_free(&uh);
    if (kind != 0) {
        vrt_hdrs_free(&resp.h);
        vrt_buf_free(&resp.body);
        VRtBuf m = {0};
        if (kind == 1) vrt_buf_str(&m, "http: ");
        else if (kind == 2) vrt_buf_str(&m, "http request failed: ");
        else if (kind == 3) vrt_buf_str(&m, "http: reading body: ");
        else vrt_buf_str(&m, "http: response body exceeds 64 MiB limit");
        vrt_buf_add(&m, err.p, err.n);
        vrt_buf_free(&err);
        vrt_raise_buf(&m);
    }
    vrt_buf_free(&err);
    VHttpResp* r = (VHttpResp*)v_arena_alloc_raw(&v_str_arena, sizeof(VHttpResp));
    r->status = resp.status;
    r->body = vrt_arena_str(resp.body.p ? resp.body.p : "", resp.body.n);
    r->proto = vrt_arena_str(resp.proto, (int64_t)strlen(resp.proto));
    r->kind = 0;
    vrt_hdrs_to_arena(&resp.h, &r->nh, &r->hk, &r->hv);
    vrt_hdrs_free(&resp.h);
    vrt_buf_free(&resp.body);
    return r;
}

static VHttpResp* v_http_get(VStr url) { return vrt_http_do("GET", url, v_str_lit("", 0), 0, NULL, NULL); }
static VHttpResp* v_http_post(VStr url, VStr body, int64_t nh, const VStr* hk, const VStr* hv) {
    return vrt_http_do("POST", url, body, nh, hk, hv);
}

// ---- proc ----
typedef struct VProcRes { int64_t status; VStr out, err; } VProcRes;

static bool vrt_is_exec(const char* p) {
    struct stat st;
    if (stat(p, &st) != 0) return false;
    if (S_ISDIR(st.st_mode)) return false;
    return (st.st_mode & 0111) != 0;
}

static VProcRes* vrt_proc_run(int argc, char** argv) {
    VRtBuf err = {0};
    char* path = NULL;
    if (strchr(argv[0], '/') == NULL) {
        const char* pe = getenv("PATH");
        if (pe == NULL) pe = "";
        const char* p = pe;
        bool dot_found = false;
        for (;;) {
            const char* e = strchr(p, ':');
            size_t n = e ? (size_t)(e - p) : strlen(p);
            char cand[4096];
            if (n == 0) snprintf(cand, sizeof cand, "./%s", argv[0]);
            else snprintf(cand, sizeof cand, "%.*s/%s", (int)n, p, argv[0]);
            if (vrt_is_exec(cand)) {
                if (n == 0 || p[0] != '/') dot_found = true;
                else path = strdup(cand);
                break;
            }
            if (!e) break;
            p = e + 1;
        }
        if (path == NULL) {
            if (dot_found) vrt_buf_fmt(&err, "proc: exec: \"%s\": cannot run executable found relative to current directory", argv[0]);
            else vrt_buf_fmt(&err, "proc: exec: \"%s\": executable file not found in $PATH", argv[0]);
            vrt_raise_buf(&err);
        }
    } else {
        path = strdup(argv[0]);
    }
    int outp[2], errp[2];
    if (pipe(outp) != 0 || pipe(errp) != 0) vrt_die("proc: pipe failed");
    // keep these pipes out of processes spawned concurrently by other threads
    fcntl(outp[0], F_SETFD, FD_CLOEXEC);
    fcntl(outp[1], F_SETFD, FD_CLOEXEC);
    fcntl(errp[0], F_SETFD, FD_CLOEXEC);
    fcntl(errp[1], F_SETFD, FD_CLOEXEC);
    posix_spawn_file_actions_t fa;
    posix_spawn_file_actions_init(&fa);
    posix_spawn_file_actions_addopen(&fa, 0, "/dev/null", O_RDONLY, 0);
    posix_spawn_file_actions_adddup2(&fa, outp[1], 1);
    posix_spawn_file_actions_adddup2(&fa, errp[1], 2);
    posix_spawn_file_actions_addclose(&fa, outp[0]);
    posix_spawn_file_actions_addclose(&fa, errp[0]);
    posix_spawn_file_actions_addclose(&fa, outp[1]);
    posix_spawn_file_actions_addclose(&fa, errp[1]);
    posix_spawnattr_t at;
    posix_spawnattr_init(&at);
    sigset_t def;
    sigemptyset(&def);
    sigaddset(&def, SIGPIPE);
    posix_spawnattr_setsigdefault(&at, &def);
    posix_spawnattr_setflags(&at, POSIX_SPAWN_SETSIGDEF);
    fflush(stdout);
    fflush(stderr);
    pid_t pid;
    char** av = (char**)malloc(sizeof(char*) * (size_t)(argc + 1));
    if (!av) vrt_die("out of memory");
    for (int i = 0; i < argc; i++) av[i] = argv[i];
    av[argc] = NULL;
    int rc = posix_spawn(&pid, path, &fa, &at, av, environ);
    free(av);
    posix_spawn_file_actions_destroy(&fa);
    posix_spawnattr_destroy(&at);
    close(outp[1]);
    close(errp[1]);
    if (rc != 0) {
        close(outp[0]);
        close(errp[0]);
        vrt_buf_fmt(&err, "proc: fork/exec %s: ", path);
        vrt_buf_errno(&err, rc);
        free(path);
        vrt_raise_buf(&err);
    }
    free(path);
    bool had = vrt_gil_release();
    VRtBuf ob = {0}, eb = {0};
    struct pollfd pf[2] = {{outp[0], POLLIN, 0}, {errp[0], POLLIN, 0}};
    int open_n = 2;
    char tmp[65536];
    while (open_n > 0) {
        int r = poll(pf, 2, -1);
        if (r < 0) {
            if (errno == EINTR) continue;
            break;
        }
        for (int k = 0; k < 2; k++) {
            if (pf[k].fd < 0 || !pf[k].revents) continue;
            ssize_t n = read(pf[k].fd, tmp, sizeof tmp);
            if (n < 0 && errno == EINTR) continue;
            if (n <= 0) {
                close(pf[k].fd);
                pf[k].fd = -1;
                open_n--;
                continue;
            }
            vrt_buf_add(k == 0 ? &ob : &eb, tmp, n);
        }
    }
    int wst = 0;
    while (waitpid(pid, &wst, 0) < 0 && errno == EINTR) {}
    vrt_gil_reacquire(had);
    VProcRes* res = (VProcRes*)v_arena_alloc_raw(&v_str_arena, sizeof(VProcRes));
    res->status = WIFEXITED(wst) ? WEXITSTATUS(wst) : -1;
    res->out = vrt_arena_str(ob.p ? ob.p : "", ob.n);
    res->err = vrt_arena_str(eb.p ? eb.p : "", eb.n);
    vrt_buf_free(&ob);
    vrt_buf_free(&eb);
    return res;
}

static VProcRes* v_proc_run(VVec_str argv) {
#ifdef VRT_SANDBOX_NO_PROC
    vrt_rt_error("sandbox: process execution denied");
#endif
    if (argv.len == 0) vrt_rt_error("proc: empty command");
    char** av = (char**)malloc(sizeof(char*) * (size_t)argv.len);
    if (!av) vrt_die("out of memory");
    for (int64_t i = 0; i < argv.len; i++) av[i] = vrt_cstr(argv.data[i]);
    // free argv copies even when the spawn raises: copy into arena-free path
    VProcRes* r;
    VTry frame;
    frame.prev = vrt_try_top;
    frame.call_depth = vrt_call_depth;
    if (setjmp(frame.jb) == 0) {
        vrt_try_top = &frame;
        r = vrt_proc_run((int)argv.len, av);
        vrt_try_top = frame.prev;
    } else {
        for (int64_t i = 0; i < argv.len; i++) free(av[i]);
        free(av);
        vrt_raise(v_exc_msg, vrt_exc_kind);
    }
    for (int64_t i = 0; i < argv.len; i++) free(av[i]);
    free(av);
    return r;
}

static VProcRes* v_proc_run_shell(VStr cmd) {
    VVec_str v = VVec_str_new();
    VVec_str_push(&v, v_str_lit("sh", 2));
    VVec_str_push(&v, v_str_lit("-c", 2));
    VVec_str_push(&v, cmd);
    VProcRes* r = v_proc_run(v);
    free(v.data);
    return r;
}

// ---- string forms (vantaStr) ----
static void vrt_buf_quote(VRtBuf* b, VStr s) {
    vrt_buf_add(b, "\"", 1);
    for (int64_t i = 0; i < s.len; i++) {
        unsigned char c = (unsigned char)s.data[i];
        switch (c) {
        case '"': vrt_buf_str(b, "\\\""); break;
        case '\\': vrt_buf_str(b, "\\\\"); break;
        case '\n': vrt_buf_str(b, "\\n"); break;
        case '\r': vrt_buf_str(b, "\\r"); break;
        case '\t': vrt_buf_str(b, "\\t"); break;
        case '\a': vrt_buf_str(b, "\\a"); break;
        case '\b': vrt_buf_str(b, "\\b"); break;
        case '\f': vrt_buf_str(b, "\\f"); break;
        case '\v': vrt_buf_str(b, "\\v"); break;
        default:
            if (c < 0x20 || c == 0x7f) vrt_buf_fmt(b, "\\x%02x", c);
            else vrt_buf_add(b, &s.data[i], 1);
        }
    }
    vrt_buf_add(b, "\"", 1);
}
static VStr vrt_buf_finish_str(VRtBuf* b) {
    VStr s = vrt_arena_str(b->p ? b->p : "", b->n);
    vrt_buf_free(b);
    return s;
}
static VStr v_http_req_str(VHttpReq* r) {
    VRtBuf b = {0};
    vrt_buf_str(&b, "<http-request ");
    vrt_buf_add(&b, r->method.data, r->method.len);
    vrt_buf_add(&b, " ", 1);
    vrt_buf_add(&b, r->path.data, r->path.len);
    vrt_buf_add(&b, ">", 1);
    return vrt_buf_finish_str(&b);
}
static VStr v_http_resp_str(VHttpResp* r) {
    VRtBuf b = {0};
    if (r == NULL || r->kind == 2) return v_str_lit("none", 4);
    if (r->kind == 1) return r->body;
    vrt_buf_fmt(&b, "Response(%lld, ", (long long)r->status);
    vrt_buf_quote(&b, r->body);
    vrt_buf_add(&b, ")", 1);
    return vrt_buf_finish_str(&b);
}
static VStr v_proc_res_str(VProcRes* r) {
    VRtBuf b = {0};
    vrt_buf_fmt(&b, "{\"status\": %lld, \"stderr\": ", (long long)r->status);
    vrt_buf_quote(&b, r->err);
    vrt_buf_str(&b, ", \"stdout\": ");
    vrt_buf_quote(&b, r->out);
    vrt_buf_add(&b, "}", 1);
    return vrt_buf_finish_str(&b);
}
`
