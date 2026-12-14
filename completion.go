// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
)

func cmdCompletion(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprint(stderr, "Usage: vanta completion <bash|zsh|fish>\n")
		return 2
	}
	switch args[0] {
	case "bash":
		fmt.Fprint(stdout, bashCompletionScript)
		return 0
	case "zsh":
		fmt.Fprint(stdout, zshCompletionScript)
		return 0
	case "fish":
		fmt.Fprint(stdout, fishCompletionScript)
		return 0
	default:
		fmt.Fprintf(stderr, "vanta completion: unsupported shell %q (use bash, zsh, or fish)\n", args[0])
		return 2
	}
}

const bashCompletionScript = `# bash completion for vanta
_vanta_completions() {
    local cur prev words cword
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    local cmds="run repl check build test fmt doc bench profile debug lsp init get search publish registry completion version help"

    if [[ ${COMP_CWORD} -eq 1 ]]; then
        COMPREPLY=( $(compgen -W "${cmds} -e --eval --version --help" -- "${cur}") )
        return 0
    fi

    case "${COMP_WORDS[1]}" in
        run)
            COMPREPLY=( $(compgen -W "--fast --interp --opt --lto --vec --pgo-generate= --pgo-use= --no-check --sandbox --allow-net --allow-proc --allow-write --allow-ffi --mem-limit --time-limit -e --eval" -- "${cur}") $(compgen -f -X '!*.@(vt|vanta)' -- "${cur}") )
            ;;
        build)
            COMPREPLY=( $(compgen -W "--native --opt --bytecode --wasm --debug --lib --freestanding --reproducible --lto --vec --pgo-generate= --pgo-use= --sandbox --allow-net --allow-proc --allow-write --allow-ffi --mem-limit --time-limit -o --target=" -- "${cur}") $(compgen -f -X '!*.@(vt|vanta)' -- "${cur}") )
            ;;
        test)
            COMPREPLY=( $(compgen -W "--interp --native" -- "${cur}") $(compgen -f -- "${cur}") )
            ;;
        profile)
            COMPREPLY=( $(compgen -W "--trace" -- "${cur}") $(compgen -f -X '!*.@(vt|vanta)' -- "${cur}") )
            ;;
        completion)
            COMPREPLY=( $(compgen -W "bash zsh fish" -- "${cur}") )
            ;;
        registry)
            COMPREPLY=( $(compgen -W "serve --dir --port" -- "${cur}") )
            ;;
        *)
            COMPREPLY=( $(compgen -f -- "${cur}") )
            ;;
    esac
}
complete -F _vanta_completions vanta
`

const zshCompletionScript = `#compdef vanta

_vanta() {
    local -a commands
    commands=(
        'run:Execute a Vanta program (--fast, --interp, --opt, -e)'
        'repl:Start interactive Vanta REPL'
        'check:Static type, borrow, ownership, and arena lifetime check'
        'build:Build standalone binary, C-ABI library, or freestanding object'
        'pyext:Build a CPython extension module'
        'test:Discover and run *_test.vt test suites'
        'fmt:Format Vanta source code'
        'doc:Generate Markdown documentation from /// comments'
        'bench:Run built-in benchmark suite vs Rust/Python/Node'
        'profile:Profile function hotspots and export Chrome Trace JSON'
        'debug:Launch interactive source-level step debugger'
        'lsp:Start Language Server Protocol (JSON-RPC stdio)'
        'init:Scaffold a new Vanta project'
        'get:Fetch dependencies into vendor/ with vanta.lock'
        'search:Search the configured package registry'
        'publish:Publish current package to a Vanta registry'
        'registry:Run a self-hosted HTTP package registry server'
        'completion:Generate shell completion scripts (bash, zsh, fish)'
        'version:Print Vanta version and build metadata'
        'help:Show CLI usage'
    )

    if (( CURRENT == 2 )); then
        _describe 'command' commands
        _files -g '*.(vt|vanta)'
        return
    fi

    case "$words[2]" in
        run)
            _arguments '--fast[Bytecode VM]' '--interp[Tree-walking interpreter]' '--opt[Zero-GC Clang/LLVM -O3]' '--lto[Link-time optimization]' '--vec[LLVM vectorizer width hint]' '--pgo-generate[Instrument for PGO]:dir:' '--pgo-use[Use merged PGO profile]:profdata:_files' '--no-check[Skip typecheck]' '--sandbox[Deny net/proc/write/FFI]' '--allow-net[Permit network]' '--allow-proc[Permit process execution]' '--allow-write[Permit filesystem writes]' '--allow-ffi[Permit extern FFI]' '--mem-limit[Memory limit MiB]:MB:' '--time-limit[Time limit seconds]:sec:' '-e[Evaluate inline code]:code:' '*:file:_files -g "*.(vt|vanta)"'
            ;;
        build)
            _arguments '--native[Go native backend]' '--opt[Zero-GC Clang/LLVM -O3]' '--wasm[WebAssembly (GOOS=js GOARCH=wasm)]' '--debug[Emit DWARF debug info]' '--lib[Build C-ABI static library + header]' '--python[Build CPython extension module]' '--freestanding[Build freestanding zero-libc object]' '--lto[Link-time optimization]' '--vec[LLVM vectorizer width hint]' '--pgo-generate[Instrument for PGO]:dir:' '--pgo-use[Use merged PGO profile]:profdata:_files' '--sandbox[Deny net/proc/write/FFI]' '--allow-net[Permit network]' '--allow-proc[Permit process execution]' '--allow-write[Permit filesystem writes]' '--allow-ffi[Permit extern FFI]' '--mem-limit[Memory limit MiB]:MB:' '--time-limit[Time limit seconds]:sec:' '--output-limit[Output limit bytes]:bytes:' '-o[Output path]:output:_files' '*:file:_files -g "*.(vt|vanta)"'
            ;;
        pyext)
            _arguments '--debug[Emit DWARF debug info]' '-o[Module name]:module:' '*:file:_files -g "*.(vt|vanta)"'
            ;;
        completion)
            _values 'shell' bash zsh fish
            ;;
        *)
            _files
            ;;
    esac
}

_vanta "$@"
`

const fishCompletionScript = `# fish completion for vanta
complete -c vanta -f
complete -c vanta -n "__fish_use_subcommand" -a "run" -d "Execute a Vanta program"
complete -c vanta -n "__fish_use_subcommand" -a "repl" -d "Start interactive REPL"
complete -c vanta -n "__fish_use_subcommand" -a "check" -d "Type, borrow, and lifetime check"
complete -c vanta -n "__fish_use_subcommand" -a "build" -d "Build executable, C-ABI lib, or object"
complete -c vanta -n "__fish_use_subcommand" -a "test" -d "Run *_test.vt test suites"
complete -c vanta -n "__fish_use_subcommand" -a "fmt" -d "Format Vanta source files"
complete -c vanta -n "__fish_use_subcommand" -a "doc" -d "Generate Markdown docs"
complete -c vanta -n "__fish_use_subcommand" -a "bench" -d "Run benchmark suite"
complete -c vanta -n "__fish_use_subcommand" -a "profile" -d "Profile function hotspots"
complete -c vanta -n "__fish_use_subcommand" -a "debug" -d "Interactive step debugger"
complete -c vanta -n "__fish_use_subcommand" -a "lsp" -d "Language Server Protocol"
complete -c vanta -n "__fish_use_subcommand" -a "init" -d "Scaffold new project"
complete -c vanta -n "__fish_use_subcommand" -a "get" -d "Fetch packages into vendor/"
complete -c vanta -n "__fish_use_subcommand" -a "search" -d "Search package registry"
complete -c vanta -n "__fish_use_subcommand" -a "publish" -d "Publish package to registry"
complete -c vanta -n "__fish_use_subcommand" -a "registry" -d "Run self-hosted package registry"
complete -c vanta -n "__fish_use_subcommand" -a "completion" -d "Generate shell completions"
complete -c vanta -n "__fish_use_subcommand" -a "version" -d "Show Vanta version"
complete -c vanta -n "__fish_seen_subcommand_from completion" -a "bash zsh fish"
complete -c vanta -n "__fish_seen_subcommand_from run" -l fast -l interp -l opt -l lto -l vec -l pgo-generate -l pgo-use -l no-check -l sandbox -l allow-net -l allow-proc -l allow-write -l allow-ffi -l mem-limit -l time-limit -s e
complete -c vanta -n "__fish_seen_subcommand_from build" -l native -l opt -l bytecode -l wasm -l debug -l lib -l freestanding -l lto -l vec -l pgo-generate -l pgo-use -l sandbox -l allow-net -l allow-proc -l allow-write -l allow-ffi -l mem-limit -l time-limit -s o
`
