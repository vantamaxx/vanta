// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// optFiberPrologue goes before optRuntimeHeader when a program uses fibers or
// channels: it switches the string arena to one arena per worker thread and
// exposes MAP_ANONYMOUS on glibc.
const optFiberPrologue = `#define VRT_FIBERS 1
#if !defined(__APPLE__) && !defined(_DEFAULT_SOURCE)
#define _DEFAULT_SOURCE 1
#endif
`

// optFiberRuntime is the --opt runtime for spawn, fibers and typed channels:
// an M:N scheduler running stackful fibers on one worker thread per core.
//
//   - Every fiber (the program's main body included) runs on its own mmap'd
//     stack with a PROT_NONE guard page below it. Stacks are reserved, not
//     committed, so a fiber costs the pages it touches; finished stacks are
//     cached for reuse.
//   - Context switches are hand-written assembly (arm64 AAPCS64 and x86_64
//     System V) that save only the callee-saved registers.
//   - Each worker owns two queues: new fibers (never run yet) and ready fibers
//     (resumable, pinned to this worker). Idle workers steal half of another
//     worker's new fibers. A fiber is pinned to the worker that first runs it
//     because the generated C reads thread-locals (try chain, call depth,
//     string arena) whose addresses the C compiler may keep across calls.
//   - Blocking on a channel or a join parks the fiber and runs another one; the
//     OS thread never blocks on a channel. A thread that is not a fiber (par
//     for workers, generator threads) blocks on a condition variable instead.
//   - vrt_nactive counts fibers that are running or queued. When the last one
//     parks or finishes, nothing can ever wake the others: the program stops
//     with the same message the Go runtime gives other backends.
//   - Under -fsanitize=thread every switch is announced through the
//     ThreadSanitizer fiber API.
//   - Under -fsanitize=address, fiber stacks are unpoisoned when allocated
//     (see vrt_stack_alloc): a finished fiber's frames are abandoned through
//     the trampoline, never returning through ASan epilogues, so their
//     redzones would otherwise stay poisoned in a cached stack and trip the
//     next tenant's context init.
const optFiberRuntime = `
// ---- Fibers, channels and the M:N scheduler ----
#include <sys/mman.h>
#include <stdatomic.h>
#include <sched.h>
#ifndef MAP_ANONYMOUS
#define MAP_ANONYMOUS MAP_ANON
#endif
#ifndef MAP_NORESERVE
#define MAP_NORESERVE 0
#endif
#if defined(__has_feature)
#if __has_feature(thread_sanitizer)
#define VRT_TSAN 1
#endif
#endif
#if defined(__SANITIZE_THREAD__) && !defined(VRT_TSAN)
#define VRT_TSAN 1
#endif
#ifdef VRT_TSAN
void* __tsan_get_current_fiber(void);
void* __tsan_create_fiber(unsigned flags);
void __tsan_destroy_fiber(void* fiber);
void __tsan_switch_to_fiber(void* fiber, unsigned flags);
#endif
#if defined(__has_feature)
#if __has_feature(address_sanitizer)
#define VRT_ASAN 1
#endif
#endif
#if defined(__SANITIZE_ADDRESS__) && !defined(VRT_ASAN)
#define VRT_ASAN 1
#endif
#ifdef VRT_ASAN
void __asan_unpoison_memory_region(const volatile void* addr, size_t size);
#endif
#ifndef VRT_FIBER_STACK
#define VRT_FIBER_STACK (8u * 1024u * 1024u)
#endif
#define VRT_STACK_CACHE 256

typedef struct VFiber VFiber;
typedef struct VWorker VWorker;

// A parked fiber or blocked thread, queued on a channel or a fiber's joiners.
typedef struct VWaiter {
    VFiber* fiber;           // NULL: an OS thread that is not a fiber
    pthread_cond_t* tcv;     // that thread's condition (waits on the owner's lock)
    void* elem;              // value to send / where to store the received value
    int status;              // 0 waiting, 1 done, 2 channel closed
    struct VWaiter* next;
} VWaiter;

struct VFiber {
    void* sp;                // saved stack pointer while switched out
    char* stack;             // mapping (guard page + VRT_FIBER_STACK bytes)
    void (*fn)(void* env, void* res);
    void* env;
    void* res;
    VWorker* home;           // the worker it is pinned to (NULL until it first runs)
    VFiber* qnext;
    // per-fiber runtime state, swapped with the worker thread's thread-locals
    VTry* try_top;
    int64_t call_depth;
    VStr exc_msg;
    const char* exc_kind;
    bool gil_held; // this fiber holds the HTTP GIL (vrt_gil_mu) while running
    // completion
    pthread_mutex_t mu;
    _Atomic int done;
    bool has_err;
    bool detached;
    bool is_main;
    VStr err_msg;
    const char* err_kind;
    VWaiter* joiners;
#ifdef VRT_TSAN
    void* tsan;
#endif
};

struct VWorker {
    pthread_mutex_t mu;
    pthread_cond_t cv;
    VFiber* rq_head;         // ready fibers pinned to this worker
    VFiber* rq_tail;
    VFiber* nq_head;         // new fibers (stealable)
    VFiber* nq_tail;
    _Atomic int64_t nwork;   // len(rq) + len(nq), readable without the lock
    int64_t nq_len;
    bool sleeping;
    void* sched_sp;
    VFiber* dead;            // finished fiber whose stack is released after switching off it
    int id;
    uint32_t seed;
#ifdef VRT_TSAN
    void* tsan;
#endif
};

static VWorker* vrt_workers = NULL;
static int vrt_nworkers = 1;
static _Atomic int64_t vrt_nactive = 0;
// Fibers sleeping on a timer, plus threads that are not fibers (par for
// workers, generator threads) while they run Vanta code: either can still
// wake a parked fiber, so no deadlock is reported while any exist.
static _Atomic int64_t vrt_npending = 0;
static _Atomic uint64_t vrt_epoch = 0;
static _Atomic int vrt_nidle = 0;
static _Atomic uint32_t vrt_rr = 0;
static size_t vrt_pagesz = 4096;
static _Thread_local VWorker* vrt_cur_worker = NULL;
static _Thread_local VFiber* vrt_cur_fiber = NULL;

// ---- Context switch: save callee-saved registers, swap stacks ----
void vrt_ctx_switch(void** save_sp, void* to_sp);
void vrt_fiber_tramp(void);
__attribute__((noreturn, used)) void vrt_fiber_entry(VFiber* f);
#if defined(__APPLE__)
#define VRT_SYM(x) "_" #x
#define VRT_FN(x) ".text\n.globl _" #x "\n.p2align 4\n_" #x ":\n"
#define VRT_FN_END(x) ""
#else
#define VRT_SYM(x) #x
#define VRT_FN(x) ".text\n.globl " #x "\n.type " #x ", @function\n.p2align 4\n" #x ":\n"
#define VRT_FN_END(x) ".size " #x ", .-" #x "\n"
#endif
#if defined(__aarch64__) || defined(__arm64__)
// AAPCS64: x19-x28, fp, lr and d8-d15 survive a call. Frame (160 bytes):
// x19..x28 at 0..72, fp at 80, lr at 88, d8..d15 at 96..152.
__asm__(
    VRT_FN(vrt_ctx_switch)
    "sub sp, sp, #160\n"
    "stp x19, x20, [sp, #0]\n"
    "stp x21, x22, [sp, #16]\n"
    "stp x23, x24, [sp, #32]\n"
    "stp x25, x26, [sp, #48]\n"
    "stp x27, x28, [sp, #64]\n"
    "stp x29, x30, [sp, #80]\n"
    "stp d8, d9, [sp, #96]\n"
    "stp d10, d11, [sp, #112]\n"
    "stp d12, d13, [sp, #128]\n"
    "stp d14, d15, [sp, #144]\n"
    "mov x9, sp\n"
    "str x9, [x0]\n"
    "mov sp, x1\n"
    "ldp x19, x20, [sp, #0]\n"
    "ldp x21, x22, [sp, #16]\n"
    "ldp x23, x24, [sp, #32]\n"
    "ldp x25, x26, [sp, #48]\n"
    "ldp x27, x28, [sp, #64]\n"
    "ldp x29, x30, [sp, #80]\n"
    "ldp d8, d9, [sp, #96]\n"
    "ldp d10, d11, [sp, #112]\n"
    "ldp d12, d13, [sp, #128]\n"
    "ldp d14, d15, [sp, #144]\n"
    "add sp, sp, #160\n"
    "ret\n"
    VRT_FN_END(vrt_ctx_switch)
    VRT_FN(vrt_fiber_tramp)
    "mov x0, x19\n"
    "bl " VRT_SYM(vrt_fiber_entry) "\n"
    "brk #1\n"
    VRT_FN_END(vrt_fiber_tramp)
);
#define VRT_CTX_FRAME 160
static void* vrt_ctx_init(char* top, VFiber* f) {
    uint64_t* fr = (uint64_t*)(top - VRT_CTX_FRAME);
    memset(fr, 0, VRT_CTX_FRAME);
    fr[0] = (uint64_t)(uintptr_t)f;                 // x19
    fr[10] = 0;                                     // fp: end of the frame chain
    fr[11] = (uint64_t)(uintptr_t)&vrt_fiber_tramp; // lr
    return fr;
}
#elif defined(__x86_64__)
// System V: rbx, rbp, r12-r15, the MXCSR control bits and the x87 control
// word survive a call. Frame (64 bytes): mxcsr/fpucw at 0, r15 8, r14 16,
// r13 24, r12 32, rbx 40, rbp 48, return address 56.
__asm__(
    VRT_FN(vrt_ctx_switch)
    "pushq %rbp\n"
    "pushq %rbx\n"
    "pushq %r12\n"
    "pushq %r13\n"
    "pushq %r14\n"
    "pushq %r15\n"
    "subq $8, %rsp\n"
    "stmxcsr (%rsp)\n"
    "fnstcw 4(%rsp)\n"
    "movq %rsp, (%rdi)\n"
    "movq %rsi, %rsp\n"
    "ldmxcsr (%rsp)\n"
    "fldcw 4(%rsp)\n"
    "addq $8, %rsp\n"
    "popq %r15\n"
    "popq %r14\n"
    "popq %r13\n"
    "popq %r12\n"
    "popq %rbx\n"
    "popq %rbp\n"
    "ret\n"
    VRT_FN_END(vrt_ctx_switch)
    VRT_FN(vrt_fiber_tramp)
    "movq %r12, %rdi\n"
    "call " VRT_SYM(vrt_fiber_entry) "\n"
    "ud2\n"
    VRT_FN_END(vrt_fiber_tramp)
);
static void* vrt_ctx_init(char* top, VFiber* f) {
    // after the final ret the trampoline starts with rsp = top - 16 (16-aligned),
    // so its call enters vrt_fiber_entry with the ABI's rsp % 16 == 8
    uint64_t* fr = (uint64_t*)(top - 80);
    memset(fr, 0, 80);
    uint32_t mxcsr = 0x1F80; uint16_t fpucw = 0x037F;
    memcpy((char*)fr, &mxcsr, 4);
    memcpy((char*)fr + 4, &fpucw, 2);
    fr[4] = (uint64_t)(uintptr_t)f;                 // r12
    fr[6] = 0;                                      // rbp
    fr[7] = (uint64_t)(uintptr_t)&vrt_fiber_tramp;  // return address
    return fr;
}
#else
#error "--opt fibers need an arm64 or x86_64 target"
#endif

// ---- Fiber stacks: reserved mappings with a guard page, cached for reuse ----
static pthread_mutex_t vrt_stack_mu = PTHREAD_MUTEX_INITIALIZER;
static char* vrt_stack_cache[VRT_STACK_CACHE];
static int vrt_stack_ncache = 0;

static char* vrt_stack_alloc(void) {
    pthread_mutex_lock(&vrt_stack_mu);
    if (vrt_stack_ncache > 0) {
        char* p = vrt_stack_cache[--vrt_stack_ncache];
        pthread_mutex_unlock(&vrt_stack_mu);
#ifdef VRT_ASAN
        // The previous tenant finished through the trampoline, so its ASan
        // frame redzones were never unpoisoned by epilogues; clear them all
        // before vrt_ctx_init writes this stack's top. Frames entering on
        // the reused stack re-poison their own redzones as usual.
        __asan_unpoison_memory_region(p + vrt_pagesz, (size_t)VRT_FIBER_STACK);
#endif
        return p;
    }
    pthread_mutex_unlock(&vrt_stack_mu);
    size_t total = (size_t)VRT_FIBER_STACK + vrt_pagesz;
    char* p = (char*)mmap(NULL, total, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
    if (p == MAP_FAILED) vrt_die("fatal error: out of memory allocating a fiber stack");
    if (mprotect(p, vrt_pagesz, PROT_NONE) != 0) vrt_die("fatal error: cannot protect a fiber stack guard page");
#ifdef VRT_ASAN
    __asan_unpoison_memory_region(p + vrt_pagesz, (size_t)VRT_FIBER_STACK);
#endif
    return p;
}

static void vrt_stack_release(char* p) {
    pthread_mutex_lock(&vrt_stack_mu);
    if (vrt_stack_ncache < VRT_STACK_CACHE) {
        vrt_stack_cache[vrt_stack_ncache++] = p;
        p = NULL;
    }
    pthread_mutex_unlock(&vrt_stack_mu);
    if (p) munmap(p, (size_t)VRT_FIBER_STACK + vrt_pagesz);
}

__attribute__((noinline, cold, noreturn))
static void vrt_deadlock(void) {
    fflush(stdout);
    fputs("fatal error: all goroutines are asleep - deadlock!\n", stderr);
    fflush(stderr);
    _exit(2);
}

// ---- Run queues ----
static void vrt_worker_wake_locked(VWorker* w) {
    if (w->sleeping) {
        w->sleeping = false;
        pthread_cond_signal(&w->cv);
    }
}

static void vrt_deadlock_check(void) {
    if (atomic_load(&vrt_nactive) == 0 && atomic_load(&vrt_npending) == 0) vrt_deadlock();
}
static inline void vrt_nactive_dec(void) {
    if (atomic_fetch_sub(&vrt_nactive, 1) == 1 && atomic_load(&vrt_npending) == 0) vrt_deadlock();
}

// make a parked fiber runnable again on the worker it is pinned to
static void vrt_ready(VFiber* f) {
    atomic_fetch_add(&vrt_nactive, 1);
    VWorker* w = f->home;
    pthread_mutex_lock(&w->mu);
    f->qnext = NULL;
    if (w->rq_tail) w->rq_tail->qnext = f; else w->rq_head = f;
    w->rq_tail = f;
    atomic_fetch_add(&w->nwork, 1);
    vrt_worker_wake_locked(w);
    pthread_mutex_unlock(&w->mu);
}

// wake a sleeping worker so it can steal newly spawned fibers
static void vrt_wake_idle(VWorker* except) {
    atomic_fetch_add(&vrt_epoch, 1);
    if (atomic_load(&vrt_nidle) == 0) return;
    int n = vrt_nworkers;
    int start = (int)(atomic_fetch_add(&vrt_rr, 1) % (uint32_t)n);
    for (int i = 0; i < n; i++) {
        VWorker* w = &vrt_workers[(start + i) % n];
        if (w == except) continue;
        pthread_mutex_lock(&w->mu);
        if (w->sleeping) {
            vrt_worker_wake_locked(w);
            pthread_mutex_unlock(&w->mu);
            return;
        }
        pthread_mutex_unlock(&w->mu);
    }
}

static void vrt_push_new(VWorker* w, VFiber* f) {
    pthread_mutex_lock(&w->mu);
    f->qnext = NULL;
    if (w->nq_tail) w->nq_tail->qnext = f; else w->nq_head = f;
    w->nq_tail = f;
    w->nq_len++;
    atomic_fetch_add(&w->nwork, 1);
    if (w != vrt_cur_worker) vrt_worker_wake_locked(w);
    pthread_mutex_unlock(&w->mu);
}

static VFiber* vrt_pop_local(VWorker* w) {
    pthread_mutex_lock(&w->mu);
    VFiber* f = w->rq_head;
    if (f) {
        w->rq_head = f->qnext;
        if (!w->rq_head) w->rq_tail = NULL;
    } else if ((f = w->nq_head) != NULL) {
        w->nq_head = f->qnext;
        if (!w->nq_head) w->nq_tail = NULL;
        w->nq_len--;
    }
    if (f) atomic_fetch_sub(&w->nwork, 1);
    pthread_mutex_unlock(&w->mu);
    return f;
}

// take half of another worker's new fibers; returns one to run now
static VFiber* vrt_steal(VWorker* self) {
    int n = vrt_nworkers;
    if (n < 2) return NULL;
    self->seed = self->seed * 1103515245u + 12345u;
    int start = (int)((self->seed >> 8) % (uint32_t)n);
    for (int i = 0; i < n; i++) {
        VWorker* v = &vrt_workers[(start + i) % n];
        if (v == self || atomic_load(&v->nwork) == 0) continue;
        pthread_mutex_lock(&v->mu);
        int64_t take = (v->nq_len + 1) / 2;
        VFiber* first = NULL;
        VFiber* rest_h = NULL;
        VFiber* rest_t = NULL;
        int64_t nrest = 0;
        for (int64_t k = 0; k < take; k++) {
            VFiber* f = v->nq_head;
            v->nq_head = f->qnext;
            if (!v->nq_head) v->nq_tail = NULL;
            v->nq_len--;
            atomic_fetch_sub(&v->nwork, 1);
            f->qnext = NULL;
            if (!first) {
                first = f;
            } else {
                if (rest_t) rest_t->qnext = f; else rest_h = f;
                rest_t = f;
                nrest++;
            }
        }
        pthread_mutex_unlock(&v->mu);
        if (!first) continue;
        if (rest_h) {
            pthread_mutex_lock(&self->mu);
            if (self->nq_tail) self->nq_tail->qnext = rest_h; else self->nq_head = rest_h;
            self->nq_tail = rest_t;
            self->nq_len += nrest;
            atomic_fetch_add(&self->nwork, nrest);
            pthread_mutex_unlock(&self->mu);
            vrt_wake_idle(self);
        }
        return first;
    }
    return NULL;
}

static VFiber* vrt_next_fiber(VWorker* w) {
    for (;;) {
        uint64_t epoch = atomic_load(&vrt_epoch);
        VFiber* f = vrt_pop_local(w);
        if (f) return f;
        if ((f = vrt_steal(w)) != NULL) return f;
        // spin briefly: a wakeup is often only microseconds away
        bool more = false;
        for (int i = 0; i < 64; i++) {
            if (atomic_load(&w->nwork) > 0 || atomic_load(&vrt_epoch) != epoch) { more = true; break; }
            sched_yield();
        }
        if (more) continue;
        pthread_mutex_lock(&w->mu);
        if (w->rq_head || w->nq_head) { pthread_mutex_unlock(&w->mu); continue; }
        atomic_fetch_add(&vrt_nidle, 1);
        if (atomic_load(&vrt_epoch) != epoch) {
            atomic_fetch_sub(&vrt_nidle, 1);
            pthread_mutex_unlock(&w->mu);
            continue;
        }
        w->sleeping = true;
        while (w->sleeping && !w->rq_head && !w->nq_head) {
            struct timespec ts;
            clock_gettime(CLOCK_REALTIME, &ts);
            ts.tv_nsec += 50 * 1000 * 1000;
            if (ts.tv_nsec >= 1000000000L) { ts.tv_sec++; ts.tv_nsec -= 1000000000L; }
            if (pthread_cond_timedwait(&w->cv, &w->mu, &ts) != 0) break;
        }
        w->sleeping = false;
        atomic_fetch_sub(&vrt_nidle, 1);
        pthread_mutex_unlock(&w->mu);
    }
}

// ---- Switching ----
static void vrt_switch_out(VFiber* f) {
    VWorker* w = vrt_cur_worker;
    f->try_top = vrt_try_top;
    f->call_depth = vrt_call_depth;
    f->exc_msg = v_exc_msg;
    f->exc_kind = vrt_exc_kind;
    // A parked fiber must not keep the HTTP GIL: the mutex is owned by this
    // OS thread, so parking while holding it (e.g. the main fiber blocked in
    // join while client fibers wait on HTTP responses) starves the handler
    // threads that need the lock to answer those very requests. Release it
    // while parked and reacquire on resume; remember ownership per fiber,
    // since the thread-local flag is shared by every fiber on this worker.
    f->gil_held = vrt_gil_held;
    if (vrt_gil_held) {
        vrt_gil_held = false;
        pthread_mutex_unlock(&vrt_gil_mu);
    }
#ifdef VRT_TSAN
    __tsan_switch_to_fiber(w->tsan, 0);
#endif
    vrt_ctx_switch(&f->sp, w->sched_sp);
    // resumed, on the same worker thread (fibers stay on their first worker)
    vrt_try_top = f->try_top;
    vrt_call_depth = f->call_depth;
    v_exc_msg = f->exc_msg;
    vrt_exc_kind = f->exc_kind;
    if (f->gil_held) {
        pthread_mutex_lock(&vrt_gil_mu);
        vrt_gil_held = true;
    } else {
        vrt_gil_held = false;
    }
}

// Park the current fiber. Called with *held locked and the fiber's waiter
// queued; returns (with *held unlocked) once a waker has made it ready.
static void vrt_park(pthread_mutex_t* held) {
    VFiber* f = vrt_cur_fiber;
    pthread_mutex_unlock(held);
    vrt_nactive_dec();
    vrt_switch_out(f);
}

// Queue w on (*head, *tail) and block until it completes; *held is the lock
// guarding the queue and is released on return.
static void vrt_block(VWaiter** head, VWaiter** tail, VWaiter* w, pthread_mutex_t* held) {
    w->fiber = vrt_cur_fiber;
    w->status = 0;
    w->next = NULL;
    if (*tail) (*tail)->next = w; else *head = w;
    *tail = w;
    if (w->fiber) {
        vrt_park(held);
        return;
    }
    // A non-fiber thread (par-for worker, generator thread) blocking here
    // must likewise not keep the HTTP GIL while it waits.
    bool gil_had = vrt_gil_held;
    if (gil_had) {
        vrt_gil_held = false;
        pthread_mutex_unlock(&vrt_gil_mu);
    }
    pthread_cond_t cv;
    pthread_cond_init(&cv, NULL);
    w->tcv = &cv;
    while (w->status == 0) pthread_cond_wait(&cv, held);
    pthread_mutex_unlock(held);
    pthread_cond_destroy(&cv);
    if (gil_had) {
        pthread_mutex_lock(&vrt_gil_mu);
        vrt_gil_held = true;
    }
}

static VWaiter* vrt_waiter_pop(VWaiter** head, VWaiter** tail) {
    VWaiter* w = *head;
    if (w) {
        *head = w->next;
        if (!*head) *tail = NULL;
    }
    return w;
}

// complete a waiter; the caller holds the lock it blocked on
static void vrt_waiter_done(VWaiter* w, int status) {
    VFiber* f = w->fiber;
    pthread_cond_t* cv = w->tcv;
    w->status = status;
    if (f) vrt_ready(f);
    else pthread_cond_signal(cv);
}

// ---- Fibers ----
__attribute__((noreturn, used)) void vrt_fiber_entry(VFiber* f) {
    VFiber* volatile fv = f;
    vrt_try_top = NULL;
    vrt_call_depth = 0;
    vrt_exc_kind = "uncaught exception: ";
    vrt_gil_held = false; // a fresh fiber owns no GIL; never inherit this worker's stale flag
    if (f->is_main) {
        // the program body: an uncaught error ends the program as before
        f->fn(f->env, f->res);
        fflush(stdout);
        exit(0);
    }
    VTry t;
    t.prev = NULL;
    t.call_depth = 0;
    vrt_try_top = &t;
    if (setjmp(t.jb) == 0) {
        fv->fn(fv->env, fv->res);
        vrt_try_top = NULL;
    } else {
        // an uncaught throw ends this fiber only; join() raises it again
        fv->has_err = true;
        fv->err_msg = v_exc_msg;
        fv->err_kind = vrt_exc_kind;
    }
    f = fv;
    vrt_try_top = NULL;
    pthread_mutex_lock(&f->mu);
    atomic_store_explicit(&f->done, 1, memory_order_release);
    VWaiter* j = f->joiners;
    f->joiners = NULL;
    while (j) {
        VWaiter* nx = j->next;
        vrt_waiter_done(j, 1);
        j = nx;
    }
    pthread_mutex_unlock(&f->mu);
    // A finishing fiber must not leak the GIL to whichever fiber this worker
    // runs next (the scheduler switches straight off this stack).
    if (vrt_gil_held) {
        vrt_gil_held = false;
        pthread_mutex_unlock(&vrt_gil_mu);
    }
    VWorker* w = vrt_cur_worker;
    w->dead = f;
    vrt_nactive_dec();
#ifdef VRT_TSAN
    __tsan_switch_to_fiber(w->tsan, 0);
#endif
    vrt_ctx_switch(&f->sp, w->sched_sp);
    __builtin_unreachable();
}

static VFiber* vrt_fiber_alloc(void (*fn)(void*, void*), void* env, size_t res_size) {
    VFiber* f = (VFiber*)calloc(1, sizeof(VFiber));
    if (!f) vrt_die("out of memory");
    f->fn = fn;
    f->env = env;
    if (res_size > 0) {
        f->res = calloc(1, res_size);
        if (!f->res) vrt_die("out of memory");
    }
    pthread_mutex_init(&f->mu, NULL);
    return f;
}

// spawn: queue a new fiber running fn(env, res); detached handles are freed
// when the fiber finishes (nothing can join them)
static VFiber* vrt_spawn(void (*fn)(void*, void*), void* env, size_t res_size, bool detached) {
    VFiber* f = vrt_fiber_alloc(fn, env, res_size);
    f->detached = detached;
    atomic_fetch_add(&vrt_nactive, 1);
    VWorker* w = vrt_cur_worker;
    if (!w) w = &vrt_workers[atomic_fetch_add(&vrt_rr, 1) % (uint32_t)vrt_nworkers];
    vrt_push_new(w, f);
    vrt_wake_idle(w);
    return f;
}

static void* vrt_fiber_join(VFiber* f) {
    if (!f) vrt_rt_error("join of an uninitialized fiber");
    if (!atomic_load_explicit(&f->done, memory_order_acquire)) {
        pthread_mutex_lock(&f->mu);
        if (!atomic_load_explicit(&f->done, memory_order_relaxed)) {
            VWaiter w;
            memset(&w, 0, sizeof w);
            VWaiter* tail = NULL;
            for (VWaiter* p = f->joiners; p; p = p->next) tail = p;
            vrt_block(&f->joiners, &tail, &w, &f->mu);
        } else {
            pthread_mutex_unlock(&f->mu);
        }
    }
    if (f->has_err) {
        vrt_pos = NULL; // like the interpreter: an error crossing a join has no position
        vrt_raise(f->err_msg, f->err_kind);
    }
    return f->res;
}

static bool vrt_fiber_done(VFiber* f) {
    return f && atomic_load_explicit(&f->done, memory_order_acquire) != 0;
}

// ---- time.sleep: a sleeping fiber parks; a timer thread readies it ----
typedef struct VTimer { struct timespec at; VFiber* fiber; struct VTimer* next; } VTimer;
static pthread_mutex_t vrt_timer_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t vrt_timer_cv = PTHREAD_COND_INITIALIZER;
static VTimer* vrt_timers = NULL;
static bool vrt_timer_started = false;
static bool vrt_ts_before(struct timespec a, struct timespec b) {
    return a.tv_sec < b.tv_sec || (a.tv_sec == b.tv_sec && a.tv_nsec < b.tv_nsec);
}
static void* vrt_timer_main(void* arg) {
    (void)arg;
    pthread_mutex_lock(&vrt_timer_mu);
    for (;;) {
        if (!vrt_timers) { pthread_cond_wait(&vrt_timer_cv, &vrt_timer_mu); continue; }
        struct timespec now;
        clock_gettime(CLOCK_REALTIME, &now);
        if (vrt_ts_before(now, vrt_timers->at)) {
            pthread_cond_timedwait(&vrt_timer_cv, &vrt_timer_mu, &vrt_timers->at);
            continue;
        }
        VTimer* t = vrt_timers;
        vrt_timers = t->next;
        vrt_ready(t->fiber);
        atomic_fetch_sub(&vrt_npending, 1);
        free(t);
    }
    return NULL;
}
// Parks the running fiber for secs seconds; false when not on a fiber.
static bool vrt_fiber_sleep(double secs) {
    VFiber* f = vrt_cur_fiber;
    if (!f) return false;
    VTimer* t = (VTimer*)calloc(1, sizeof(VTimer));
    if (!t) vrt_die("out of memory");
    clock_gettime(CLOCK_REALTIME, &t->at);
    double whole = (double)(int64_t)secs;
    t->at.tv_sec += (time_t)whole;
    t->at.tv_nsec += (long)((secs - whole) * 1e9);
    while (t->at.tv_nsec >= 1000000000L) { t->at.tv_sec++; t->at.tv_nsec -= 1000000000L; }
    t->fiber = f;
    pthread_mutex_lock(&vrt_timer_mu);
    if (!vrt_timer_started) {
        pthread_t th;
        if (pthread_create(&th, NULL, vrt_timer_main, NULL) != 0) vrt_die("fatal error: cannot start the timer thread");
        pthread_detach(th);
        vrt_timer_started = true;
    }
    VTimer** pp = &vrt_timers;
    while (*pp && !vrt_ts_before(t->at, (*pp)->at)) pp = &(*pp)->next;
    t->next = *pp;
    *pp = t;
    atomic_fetch_add(&vrt_npending, 1);
    pthread_cond_signal(&vrt_timer_cv);
    vrt_park(&vrt_timer_mu);
    return true;
}

// ---- Typed channels (values are moved through by memcpy) ----
typedef struct VChan {
    pthread_mutex_t mu;
    int64_t esz;
    int64_t cap;
    int64_t len;
    int64_t head;
    char* buf;
    bool closed;
    VWaiter* rq_h;           // parked receivers
    VWaiter* rq_t;
    VWaiter* sq_h;           // parked senders
    VWaiter* sq_t;
} VChan;

static VChan* vrt_chan_new(int64_t esz, int64_t cap) {
    if (cap < 0) vrt_rt_error("chan capacity must be >= 0");
    VChan* c = (VChan*)calloc(1, sizeof(VChan));
    if (!c) vrt_die("out of memory");
    pthread_mutex_init(&c->mu, NULL);
    c->esz = esz > 0 ? esz : 1;
    c->cap = cap;
    if (cap > 0) {
        c->buf = (char*)malloc((size_t)cap * (size_t)c->esz);
        if (!c->buf) vrt_die("out of memory");
    }
    return c;
}

static void vrt_chan_send(VChan* c, const void* v) {
    if (!c) vrt_rt_error("send on an uninitialized channel");
    pthread_mutex_lock(&c->mu);
    if (c->closed) {
        pthread_mutex_unlock(&c->mu);
        vrt_rt_error("send on closed channel");
    }
    VWaiter* r = vrt_waiter_pop(&c->rq_h, &c->rq_t);
    if (r) {
        memcpy(r->elem, v, (size_t)c->esz);
        vrt_waiter_done(r, 1);
        pthread_mutex_unlock(&c->mu);
        return;
    }
    if (c->len < c->cap) {
        memcpy(c->buf + ((c->head + c->len) % c->cap) * c->esz, v, (size_t)c->esz);
        c->len++;
        pthread_mutex_unlock(&c->mu);
        return;
    }
    VWaiter w;
    memset(&w, 0, sizeof w);
    w.elem = (void*)v;
    vrt_block(&c->sq_h, &c->sq_t, &w, &c->mu);
    if (w.status == 2) vrt_rt_error("send on closed channel");
}

// receive into out; false once the channel is closed and drained
static bool vrt_chan_recv(VChan* c, void* out) {
    if (!c) vrt_rt_error("receive from an uninitialized channel");
    pthread_mutex_lock(&c->mu);
    if (c->len > 0) {
        memcpy(out, c->buf + c->head * c->esz, (size_t)c->esz);
        c->head = (c->head + 1) % c->cap;
        c->len--;
        VWaiter* s = vrt_waiter_pop(&c->sq_h, &c->sq_t);
        if (s) {
            memcpy(c->buf + ((c->head + c->len) % c->cap) * c->esz, s->elem, (size_t)c->esz);
            c->len++;
            vrt_waiter_done(s, 1);
        }
        pthread_mutex_unlock(&c->mu);
        return true;
    }
    VWaiter* s = vrt_waiter_pop(&c->sq_h, &c->sq_t);
    if (s) {
        memcpy(out, s->elem, (size_t)c->esz);
        vrt_waiter_done(s, 1);
        pthread_mutex_unlock(&c->mu);
        return true;
    }
    if (c->closed) {
        pthread_mutex_unlock(&c->mu);
        return false;
    }
    VWaiter w;
    memset(&w, 0, sizeof w);
    w.elem = out;
    vrt_block(&c->rq_h, &c->rq_t, &w, &c->mu);
    return w.status == 1;
}

static void vrt_chan_recv_val(VChan* c, void* out) {
    if (!vrt_chan_recv(c, out)) vrt_rt_error("receive from closed channel");
}

static void vrt_chan_close(VChan* c) {
    if (!c) vrt_rt_error("close of an uninitialized channel");
    pthread_mutex_lock(&c->mu);
    if (c->closed) {
        pthread_mutex_unlock(&c->mu);
        vrt_rt_error("close of closed channel");
    }
    c->closed = true;
    VWaiter* w;
    while ((w = vrt_waiter_pop(&c->rq_h, &c->rq_t)) != NULL) vrt_waiter_done(w, 2);
    while ((w = vrt_waiter_pop(&c->sq_h, &c->sq_t)) != NULL) vrt_waiter_done(w, 2);
    pthread_mutex_unlock(&c->mu);
}

// ---- Workers ----
static void vrt_sched_loop(VWorker* w) {
    for (;;) {
        VFiber* f = vrt_next_fiber(w);
        if (!f->home) {
            f->home = w;
            f->stack = vrt_stack_alloc();
            f->sp = vrt_ctx_init(f->stack + vrt_pagesz + (size_t)VRT_FIBER_STACK, f);
#ifdef VRT_TSAN
            f->tsan = __tsan_create_fiber(0);
#endif
        }
        vrt_cur_fiber = f;
#ifdef VRT_TSAN
        __tsan_switch_to_fiber(f->tsan, 0);
#endif
        vrt_ctx_switch(&w->sched_sp, f->sp);
        vrt_cur_fiber = NULL;
        VFiber* d = w->dead;
        if (d) {
            w->dead = NULL;
#ifdef VRT_TSAN
            __tsan_destroy_fiber(d->tsan);
#endif
            vrt_stack_release(d->stack);
            d->stack = NULL;
            if (d->detached) {
                pthread_mutex_destroy(&d->mu);
                free(d->res);
                free(d);
            }
        }
    }
}

static void* vrt_worker_main(void* arg) {
    VWorker* w = (VWorker*)arg;
    vrt_cur_worker = w;
#ifdef VRT_TSAN
    w->tsan = __tsan_get_current_fiber();
#endif
    vrt_sched_loop(w);
    return NULL;
}

static void (*vrt_main_fn)(void);
static void vrt_main_thunk(void* env, void* res) {
    (void)env; (void)res;
    vrt_main_fn();
}

// Run the program body as the first fiber; never returns (the body's end
// exits the process, like returning from main).
__attribute__((noreturn))
static void vrt_sched_main(void (*body)(void)) {
    long ps = sysconf(_SC_PAGESIZE);
    if (ps > 0) vrt_pagesz = (size_t)ps;
    long n = sysconf(_SC_NPROCESSORS_ONLN);
    const char* env = getenv("VANTA_FIBER_WORKERS");
    if (env && *env) n = atol(env);
    if (n < 1) n = 1;
    if (n > 256) n = 256;
    vrt_nworkers = (int)n;
    vrt_workers = (VWorker*)calloc((size_t)n, sizeof(VWorker));
    if (!vrt_workers) vrt_die("out of memory");
    for (int i = 0; i < vrt_nworkers; i++) {
        pthread_mutex_init(&vrt_workers[i].mu, NULL);
        pthread_cond_init(&vrt_workers[i].cv, NULL);
        vrt_workers[i].id = i;
        vrt_workers[i].seed = 2654435761u * (uint32_t)(i + 1);
    }
    vrt_main_fn = body;
    VFiber* mf = vrt_fiber_alloc(vrt_main_thunk, NULL, 0);
    mf->is_main = true;
    atomic_store(&vrt_nactive, 1);
    vrt_push_new(&vrt_workers[0], mf);
    for (int i = 1; i < vrt_nworkers; i++) {
        pthread_t th;
        pthread_attr_t at;
        pthread_attr_init(&at);
        pthread_attr_setstacksize(&at, 1u << 20);
        if (pthread_create(&th, &at, vrt_worker_main, &vrt_workers[i]) != 0) vrt_die("fatal error: cannot start a fiber worker thread");
        pthread_detach(th);
        pthread_attr_destroy(&at);
    }
    vrt_worker_main(&vrt_workers[0]);
    abort();
}
`
