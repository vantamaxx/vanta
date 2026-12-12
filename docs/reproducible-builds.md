# Reproducible & cross builds (`--opt`)

## Reproducible builds

```sh
vanta build --opt --reproducible prog.vt -o prog
SOURCE_DATE_EPOCH=1700000000 vanta build --opt prog.vt -o prog   # same effect
```

With `--reproducible` (or `SOURCE_DATE_EPOCH` set), two builds of the
same source in different directories produce byte-identical artifacts:
build paths are mapped out of the object (`-ffile-prefix-map` /
`-fdebug-prefix-map` over the source dir, the output dir, and the temp
build dir), `__DATE__`/`__TIME__` are clamped via `-Wdate-time` to the
epoch, and static archives are written with `llvm-ar` in deterministic
mode when available. Verified for executables and `--lib` archives
(sha256-identical across directories; see `TestOptReproducibleBuilds`).

Limits: reproducibility is per-machine/toolchain (same clang version
and target). PGO profiles and LTO are outside the reproducible
guarantee unless the profile data is itself identical. The `--opt`
artifact cache key includes target/reproducibility inputs, so cached
artifacts are never served across differing configurations.

## Cross-compilation

```sh
vanta build --opt --target=aarch64-unknown-linux-gnu prog.vt -o prog
vanta build --opt --freestanding --target=aarch64-unknown-linux-gnu prog.vt -o prog.o
```

Supported canonical triples (aliases like `arm64-...`, `amd64-...`,
darwin version suffixes, and `pc`/`unknown` linux vendors normalize):
`x86_64-unknown-linux-gnu`, `aarch64-unknown-linux-gnu`,
`x86_64-unknown-linux-musl`, `aarch64-unknown-linux-musl`,
`aarch64-apple-darwin`, `x86_64-apple-darwin`,
`x86_64-pc-windows-gnu`, `aarch64-pc-windows-msvc`,
`x86_64-unknown-none`, `aarch64-unknown-none`, `arm-none-eabi`.

Executable cross builds need a matching sysroot/linker on the host
(clang `-B` plumbing is passed through from the environment); when the
host cannot link for the target, the build fails with the clang error
surfaced verbatim. Freestanding (`--freestanding`) cross objects are
compile-only and work on any host with a clang driver. Unsupported
triples fail before compilation with a `VANTA090` unsupported-target
diagnostic listing the supported set. The host triple is never
reported as a cross build (`--target` equal to the host is a host build).

`--native --target=goos/goarch` cross-compiles through the Go toolchain
as before; see `docs/capability-matrix.md`.
