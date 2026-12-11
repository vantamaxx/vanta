# Calling C from Vanta

Vanta calls C functions directly under `--opt`. You declare them with
`extern fn` and C-typed parameters. `vanta bindgen` can write those
declarations for you from a C header.

```vanta
@header("sqlite3.h")      // #include <sqlite3.h> in the generated C
@link("sqlite3")          // -lsqlite3 when linking
extern type sqlite3       // an opaque C handle (sqlite3*)

extern fn sqlite3_open(filename: cstr, out: &mut sqlite3) -> i32
extern fn sqlite3_errmsg(db: sqlite3) -> cstr
extern fn sqlite3_close(db: sqlite3) -> i32

let mut db: sqlite3 = none
if sqlite3_open(":memory:", &mut db) != 0 { throw sqlite3_errmsg(db) }
sqlite3_close(db)
```

Run it with `vanta run --opt main.vt`, or build it with `vanta build --opt main.vt -o app`.

## Backends

| Backend | Bodiless `extern fn` |
|---|---|
| `--opt` (run / build / test) | Calls C directly. `@header`, `@include`, `@link` and `@cname` apply. |
| `--native` | Calls only a Go `Ext_<name>` function in a project `ffi.go` (see `examples/ffi/`). It does not read `@header` or `@link`. |
| VM (default) and `--interp` | Runtime error: `extern function 'f' is implemented in C and needs a compiled backend (...)` |

An `extern fn` with a body runs that body on the VM, the interpreter, and
`--native` builds without an `ffi.go`. Under `--opt` it uses the body unless
`@cname` names a C symbol.

`vanta check` type-checks C declarations on every backend. You can import a
binding module anywhere; you only need `--opt` to run it.

## Types at the C boundary

| Vanta | C | Notes |
|---|---|---|
| `i8` `i16` `i32` `i64` | `int8_t` … `int64_t` | A Vanta `int`. Values outside the range raise a runtime error. |
| `u8` `u16` `u32` `u64` | `uint8_t` … `uint64_t` | Negative values raise an error. A `u64` result above `2^63-1` raises an error. |
| `isize` `usize` | `intptr_t` `size_t` | |
| `f32` `f64` | `float` `double` | A Vanta `float`. |
| `bool` | `bool` | |
| `int`, `float` | `int64_t`, `double` | |
| `cstr` | `const char *` | Argument: Vanta passes a NUL-terminated copy and frees it after the call. A string that contains `\x00` raises an error. Result: Vanta copies the text and does not free the C string. A `NULL` result becomes `""`. |
| `cstr?` | `const char *` | Argument: `none` passes `NULL`. |
| `owned_cstr` | `char *` (result) | Vanta copies the text and then calls `free()` on the C string. Use it for functions that return memory from `malloc`, such as `strdup`. |
| `extern type T` | `T *` | An opaque handle. `none` is `NULL`. Use `h.is_null()` and `h.addr()` on it. Handles of different types do not mix. |
| `cptr` | `void *` | Any pointer. Every handle converts to `cptr`. `cptr(n)` makes one from an integer, e.g. `cptr(-1)` for `SQLITE_TRANSIENT`. |
| `&mut i32` (any number type) | `int32_t *` | An out-parameter. Vanta checks the range before the call and copies the value back after it. |
| `&mut T` (handle) / `&mut cptr` | `T **` / `void **` | Out-parameters such as `sqlite3_open(…, &mut db)`. |
| `rawbuf` (parameter) | `void *` | Passes the bytes of a `raw.alloc` buffer. |

`i32`, `cstr` and the other C names exist so that `extern` declarations
match their C prototypes. In ordinary Vanta code `i32` is simply `int`, and
`cstr`/`owned_cstr` are an error outside `extern fn` signatures.

There are no callbacks, structs passed by value, or variadic calls. A
function-pointer parameter is a `cptr`, and you can pass `none` to it.

## Attributes

- `@header("x.h")`: `#include <x.h>`. If `x.h` exists next to the source
  file, Vanta includes that file by its absolute path instead.
  `@header("<x.h>")` and `@header("\"x.h\"")` are passed through unchanged.
  With any `@header`, each extern call goes to the declaration in the header
  as `(name)(args)`. The parentheses keep a function-like macro, such as
  zlib's `gzgetc`, from replacing the real function. Without a header, Vanta
  declares the prototype itself.
- `@include("dir")`: adds `-I dir`, resolved against the source file.
- `@link("sqlite3")`: links the library. You can write `sqlite3`, `-lsqlite3`
  or `libsqlite3`, a path to a `.a`/`.so`/`.dylib`/`.o` file, or a raw flag
  such as `-framework Foundation`.
- `@cname("sqlite3_open") extern fn open_db(...)`: gives the Vanta function a
  different name from the C symbol.

The attributes may appear in an imported module. Vanta collects them from the
whole program. It emits a C wrapper only for externs the program calls, so a
binding file may declare functions that the installed library version lacks.

## `vanta bindgen`

```
vanta bindgen <header.h> [-o out.vt] [--prefix sqlite3_] [--strip-prefix]
              [--link lib] [-I dir]... [-D NAME[=value]]...
```

Bindgen runs the C preprocessor (`cc -E`, falling back to `clang`). It then
parses the declarations that come from the header file itself and writes:

- one `extern type` for each struct, opaque struct or pointer typedef used as a handle;
- `const` declarations for integer and string `#define`s and for enum values;
- one `extern fn` for each function prototype.

Constants come from `cc -dM -E`, so they include values defined by
expressions, e.g. `#define SQLITE_IOERR_READ (SQLITE_IOERR | (1<<8))`.

`--prefix p` keeps only names that start with `p`. Constants match without
case and without a trailing version digit, so `--prefix sqlite3_` also keeps
`SQLITE_OK`. `--strip-prefix` drops the prefix and emits `@cname`. `--link`
writes `@link` lines. The output is deterministic and already formatted by
`vanta fmt`.

Bindgen skips declarations it cannot bind safely. Each skip appears in a
comment block at the end of the file:

| Skipped | Why |
|---|---|
| variadic functions (`printf(const char *, ...)`) | Vanta has no variadic C calls. |
| `va_list` parameters | Same reason. |
| structs and unions passed by value | Only pointers cross the boundary. |
| unsupported types (`long double`, `__int128`, …) | No Vanta equivalent. |
| function-like macros, non-integer `#define`s | They are not values. |

Two other cases are bound with a narrower type. A function-pointer
parameter becomes `cptr`, and Vanta has no callbacks. A union pointer also
becomes `cptr`. Functions that return a non-const `char *` get a comment:
Vanta copies the result but does not free it. If the C function hands
ownership to the caller, edit the return type to `owned_cstr`.

On macOS's `sqlite3.h` (SQLite 3.54): 280 functions, 13 types, 496 constants,
and 15 skips. The skips are 8 variadic functions, 3 `va_list` functions, and
4 macros (`SQLITE_STATIC`, `SQLITE_TRANSIENT`, `SQLITE_EXTERN`,
`SQLITE_STDCALL`). `zlib.h` gives 79 functions, 3 types and 37 constants.

## Example: packages/sqlite

[`packages/sqlite`](../packages/sqlite) is generated bindings plus a safe
wrapper:

- `sqlite3_ffi.vt`: `vanta bindgen sqlite3.h --prefix sqlite3_ --link sqlite3 -o sqlite3_ffi.vt`
- `sqlite.vt`: `open`, `Db.exec/query/prepare`, and `Stmt.bind_*/step/column_*`.
  Statements and connections close through `drop`. Failing result codes
  become Vanta errors.

```
vanta run --opt packages/sqlite/examples/todo.vt
vanta test --opt packages/sqlite/tests
```

## Example: packages/blas

[`packages/blas`](../packages/blas) binds a system CBLAS (146 functions
from `vecLib/cblas.h` on macOS): `blas_ffi.vt` is the generated output
(`vanta bindgen vecLib/cblas.h --prefix cblas_ --link "-framework Accelerate" -o blas_ffi.vt`),
and `blas.vt` wraps `ddot`/`dnrm2`/`dasum` over `array<f64>` buffers by
redeclaring those kernels with `rawbuf` parameters (bindgen types buffer
pointers as `cptr`; `rawbuf` is how a buffer crosses as `void *`).

```
vanta run --opt packages/blas/examples/dot.vt
vanta test --opt packages/blas/tests
```

On Linux, regenerate against your `cblas.h` with `--link blas` instead.

## Calling Vanta from Python

The `--opt --lib` C ABI can be wrapped as a CPython extension module
with `vanta build --opt --lib --python <src.vt> -o <module>` (or
`vanta pyext`). Strings, scalar lists, typed arrays, and simple structs
cross that boundary too, and contiguous `float64`/`int64` buffers
(NumPy) are viewed without a copy. See
[python-interop.md](python-interop.md).
