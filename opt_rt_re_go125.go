// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

//go:build go1.25

package main

import "unicode"

// Go 1.25 taught regexp/syntax the Assigned class and the long category
// aliases (\p{Letter}); the --opt engine follows the toolchain it is built with.

func optReNewNames() []string {
	names := []string{"Assigned"}
	for k := range unicode.CategoryAliases {
		names = append(names, optReCanonicalName(k))
	}
	return names
}

func optReLookupNew(name string) (tab, fold *unicode.RangeTable, sign int, ok bool) {
	if name == "Assigned" {
		return unicode.Cn, unicode.Cn, -1, true
	}
	for alias, actual := range unicode.CategoryAliases {
		if optReCanonicalName(alias) == name {
			return unicode.Categories[actual], unicode.FoldCategory[actual], +1, true
		}
	}
	return nil, nil, 0, false
}
