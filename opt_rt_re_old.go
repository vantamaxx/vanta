// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

//go:build !go1.25

package main

import "unicode"

// Before Go 1.25 regexp/syntax had no Assigned class or category aliases.

func optReNewNames() []string { return nil }

func optReLookupNew(name string) (tab, fold *unicode.RangeTable, sign int, ok bool) {
	return nil, nil, 0, false
}
