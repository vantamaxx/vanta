// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"path/filepath"
	"strings"
)

func FileDirOf(path string) string {
	if path == "" || path == "<stdin>" || path == "<repl>" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Dir(path)
	}
	return filepath.Dir(abs)
}

func FormatErr(err error) string {
	if ve, ok := err.(*VantaError); ok {
		base := FormatErrInner(ve)
		if len(ve.Trace) > 0 {
			return base + "\nstack:\n  " + strings.Join(ve.Trace, "\n  ")
		}
		return base
	}
	return err.Error()
}

func FormatErrInner(ve *VantaError) string {
	if ve.Msg != "" {
		if ve.Span.File != "" || ve.Span.Line > 0 {
			return fmt.Sprintf("%s: %s", ve.Span.String(), ve.Msg)
		}
		return ve.Msg
	}
	if ve.Span.File != "" || ve.Span.Line > 0 {
		return fmt.Sprintf("%s: thrown: %s", ve.Span.String(), VantaStr(ve.Val))
	}
	return fmt.Sprintf("thrown: %s", VantaStr(ve.Val))
}
