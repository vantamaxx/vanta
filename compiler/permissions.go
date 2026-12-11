// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"path/filepath"
	"strings"
)

func ValidatePermissionPath(capability, p string) string {
	if p == "" {
		return fmt.Sprintf("permissions: %s requires a non-empty relative path", capability)
	}
	if strings.ContainsRune(p, '\x00') {
		return fmt.Sprintf("permissions: %s path %q must not contain NUL bytes", capability, p)
	}
	if strings.Contains(p, "\\") {
		return fmt.Sprintf("permissions: %s path %q must use forward slashes, not backslashes", capability, p)
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':' && IsASCIILetter(p[0])) {
		return fmt.Sprintf("permissions: %s path %q must be a relative path, not an absolute path", capability, p)
	}
	for _, elem := range strings.Split(p, "/") {
		if elem == ".." {
			return fmt.Sprintf("permissions: %s path %q must not contain \"..\" escapes", capability, p)
		}
	}
	return ""
}

func IsASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// sandboxBaseDirForFile is the directory manifest roots are anchored to:
// the directory containing the source file, or the working directory for
// pseudo-files (<eval>, <stdin>, <repl>, "").
