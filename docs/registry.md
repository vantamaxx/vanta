# Package registry, versioning, reproducible installs

Vanta packages vendored with `vanta get` are pinned by `vanta.lock`
in the project root: per package it records the fetch source, the
resolved version (from the package's `vanta.toml`), the vendored
directory, and the SHA-256 of the installed tree (`recordLock` in
`get.go`).

On `vanta get <pkg>`:

- if `vanta.lock` has an entry, the installed tree's checksum must
  match it (and the registry checksum must match it too); a mismatch
  fails with a clear error — pass `--update` after an intentional
  change to refresh the lock;
- fresh installs record the lock entry from the verified checksum.

Sources: a git URL/path, or a bare name resolved through a registry
index (`$VANTA_REGISTRY`, default the project's own `packages/index.json`
layout). Self-host one with `vanta registry serve`.
`vanta publish` registers the current package (name/version from
`vanta.toml`). The in-repo index (`packages/index.json`) is the
built-in catalog; there is no public hosted registry yet — hosting is
operational, the protocol + lockfile machinery is complete and
tested (`TestPackagesIndex` vendoring round-trip).
