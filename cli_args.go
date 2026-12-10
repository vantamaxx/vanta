// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// The `--` argument separator.
//
// `vanta run file.vt -- a b` passes `a b` to the program: one `--` right
// after the file (or after `-e code`) separates vanta's own arguments from the
// program's and is not passed through. A `--` before the file ends vanta's
// option parsing (`vanta run -- -weird-name.vt`). `vanta build` and
// `vanta test` take no program arguments, so a `--` there only ends option
// parsing and is dropped. Only the first `--` is consumed: in
// `vanta run f.vt -- -- x` the program sees `["--", "x"]`.

// dropArgSeparator removes the first `--` from args; every argument after it
// is kept verbatim.
func dropArgSeparator(args []string) ([]string, int) {
	for i, a := range args {
		if a == "--" {
			out := make([]string, 0, len(args)-1)
			out = append(out, args[:i]...)
			return append(out, args[i+1:]...), i
		}
	}
	return args, -1
}

// stripLeadingSeparator drops one leading `--` from a program's arguments.
func stripLeadingSeparator(progArgs []string) []string {
	if len(progArgs) > 0 && progArgs[0] == "--" {
		return progArgs[1:]
	}
	return progArgs
}
