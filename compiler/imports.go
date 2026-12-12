// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"os"
	"path/filepath"
	"strings"
)

func secNearestRoot(dir string) string {
	for {
		if SecHasProjectMarker(dir) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// secImportSearchRoot returns the directory at which the upward search for a
// bare import must stop, or "" when the importing file is not inside any
// project. A vendored package that ships its own vanta.toml
// (<project>/vendor/<pkg>/vanta.toml) is not treated as the boundary, so it can
// still see its sibling packages in the enclosing project's vendor/.
func secImportSearchRoot(dir string) string {
	root := secNearestRoot(dir)
	for root != "" && filepath.Base(filepath.Dir(root)) == "vendor" {
		outer := secNearestRoot(filepath.Dir(filepath.Dir(root)))
		if outer == "" {
			break
		}
		root = outer
	}
	return root
}

// ResolveImportPath resolves an import path relative to fromDir.
// Explicit ./ ../ paths resolve relative to the importer; bare paths
// search for <path>.vt or vendor/<path>/<path>.vt from the importer's
// directory upward, but never above the project root (the nearest ancestor
// holding vanta.toml or .git). Outside a project only the importer's own
// directory is searched: walking further up would let a file planted in a
// shared parent such as /tmp be imported and executed.
func ResolveImportPath(path, fromDir string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		return filepath.Join(fromDir, path)
	}
	dir := fromDir
	if dir == "" {
		dir = "."
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	root := secImportSearchRoot(dir)
	for {
		c1 := filepath.Join(dir, path+".vt")
		if fileExists(c1) {
			return c1
		}
		c2 := filepath.Join(dir, "vendor", path, filepath.Base(path)+".vt")
		if fileExists(c2) {
			return c2
		}
		if root == "" || dir == root {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join(fromDir, path)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func SecHasProjectMarker(dir string) bool {
	if fileExists(filepath.Join(dir, "vanta.toml")) {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// secNearestRoot returns the nearest ancestor of dir (dir included) that is a
// project root, or "" when there is none.
