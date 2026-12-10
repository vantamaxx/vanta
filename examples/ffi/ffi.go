// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// Native implementations linked by `vanta build --native`.
// Signatures must mirror the Vanta declarations (float64/int64/string/bool,
// or any/*VList/*VDict from the transpiler prelude for dynamic values).
// This file may also use cgo (import "C") to link C libraries.

import "math"

func Ext_hypot(x, y float64) float64 { return math.Hypot(x, y) }
