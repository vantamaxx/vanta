// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// C interop types.
//
// `extern fn` declarations describe C functions with C-sized types. At the
// Vanta level every C integer type is an `int` and every C floating type is a
// `float`; the declared width only matters at the call boundary, where the
// compiled backends check that the value fits (a runtime error otherwise, like
// any other integer overflow). C strings are Vanta strings, and pointers are
// either opaque handles (`extern type sqlite3`) or the untyped `cptr`.

// ffiIntType describes one fixed-width C integer type.
