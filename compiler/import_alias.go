// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"path/filepath"
	"strings"
)

func ImportAlias(d *ImportStmt) string {
	if d.Alias != "" {
		return d.Alias
	}
	base := filepath.Base(d.Path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}
