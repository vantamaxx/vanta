#!/usr/bin/env python3
"""Generate the AgentBench task set (src/tools/agentbench/tasks/).

Each task is defined once here with:
  - a language-neutral prompt (spec + worked example derived from case 1),
  - a reference solution in Vanta (all tasks),
  - reference solutions in Python / Rust for subsets,
  - hidden test cases (tests/cases.json) whose expected outputs are computed
    by an independent Python oracle (`expect`), not by running the refs.

Re-run:  python3 src/tools/agentbench/tools/generate_tasks.py
Output:  src/tools/agentbench/tasks/<id>/  and  src/tools/agentbench/tasks/heldout/<id>/
"""
import json
import os
import shutil
import textwrap

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TASKS_DIR = os.path.join(ROOT, "tasks")

TASKS = []


def task(tid, category, difficulty, title, spec, vanta, cases, expect,
         python=None, rust=None, heldout=False, float_tol=None, interface="args"):
    TASKS.append(dict(
        id=tid, category=category, difficulty=difficulty, title=title,
        spec=spec, vanta=vanta, cases=cases, expect=expect, python=python,
        rust=rust, heldout=heldout, float_tol=float_tol, interface=interface))


# ----------------------------------------------------------------- oracles

def out_lines(lines):
    return "".join(str(x) + "\n" for x in lines)


def lines_of(text):
    if text == "":
        return []
    ls = text.split("\n")
    if ls and ls[-1] == "":
        ls.pop()
    return ls


def b(x):
    return "true" if x else "false"


# ------------------------------------------------------- shared Vanta bits

JOIN = r'''
fn join_space(xs) {
    let mut s = ""
    for i in 0..xs.len() {
        if i > 0 { s += " " }
        s += str(xs[i])
    }
    return s
}
'''

LINES_FN = r'''
import "io"
fn input_lines() -> list<string> {
    let text = io.read_file("input.txt")
    if text == "" {
        let e: list<string> = []
        return e
    }
    let mut ls = text.split("\n")
    if ls[ls.len() - 1] == "" { ls.pop() }
    return ls
}
'''

SORTED_KEYS = r'''
fn sorted_keys(m) {
    return sorted(m.keys())
}
'''

# =================================================================== CLI

def _cli01_expect(args, inputs):
    name = args[0] if args else "world"
    return (f"Hello, {name}!\n", None)

task("cli-01-greet", "cli-tools", "easy", "Greet by name",
     "Print a greeting. If at least one argument is given, greet the first "
     "argument; otherwise greet `world`. Format: `Hello, NAME!` followed by "
     "a newline. Extra arguments are ignored.",
     r'''let name = if args.len() > 0 { args[0] } else { "world" }
print("Hello, ${name}!")
''',
     [dict(name="named", args=["Ada"], inputs={}),
      dict(name="unnamed", args=[], inputs={}),
      dict(name="extra", args=["Grace", "Hopper"], inputs={})],
     _cli01_expect)

def _sum_expect(args, inputs):
    return (str(sum(int(a) for a in args)) + "\n", None)

task("cli-02-sum-args", "cli-tools", "easy", "Sum integer arguments",
     "Print the sum of all integer arguments, one per... as a single integer "
     "followed by a newline. With no arguments print `0`. Arguments are "
     "decimal integers, possibly negative.",
     r'''let nums = [int(a) for a in args]
let mut total = 0
for n in nums { total += n }
print(total)
''',
     [dict(name="basic", args=["1", "2", "3", "4"], inputs={}),
      dict(name="empty", args=[], inputs={}),
      dict(name="negative", args=["10", "-3", "2"], inputs={})],
     _sum_expect,
     python=r'''import sys
print(sum(int(a) for a in sys.argv[1:]))
''',
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut total: i64 = 0;
    for a in &args { total += a.parse::<i64>().unwrap(); }
    println!("{}", total);
}
''')

def _prod_expect(args, inputs):
    p = 1
    for a in args:
        p *= int(a)
    return (str(p) + "\n", None)

task("cli-03-product-args", "cli-tools", "easy", "Product of integer arguments",
     "Print the product of all integer arguments as a single integer "
     "followed by a newline. The product of no arguments is `1`. One "
     "argument prints that argument.",
     r'''let nums = [int(a) for a in args]
let mut p = 1
for n in nums { p *= n }
print(p)
''',
     [dict(name="basic", args=["2", "3", "4"], inputs={}),
      dict(name="empty", args=[], inputs={}),
      dict(name="with-zero", args=["5", "0", "9"], inputs={})],
     _prod_expect)

def _max_expect(args, inputs):
    if not args:
        return ("none\n", None)
    return (str(max(int(a) for a in args)) + "\n", None)

task("cli-04-max-arg", "cli-tools", "easy", "Maximum argument",
     "Print the largest integer argument. With no arguments print `none`.",
     r'''if args.len() == 0 {
    print("none")
} else {
    let nums = [int(a) for a in args]
    let mut best = nums[0]
    for n in nums { if n > best { best = n } }
    print(best)
}
''',
     [dict(name="basic", args=["3", "9", "4"], inputs={}),
      dict(name="empty", args=[], inputs={}),
      dict(name="all-negative", args=["-5", "-2", "-9"], inputs={})],
     _max_expect)

def _min_expect(args, inputs):
    if not args:
        return ("none\n", None)
    return (str(min(int(a) for a in args)) + "\n", None)

task("cli-05-min-arg", "cli-tools", "easy", "Minimum argument",
     "Print the smallest integer argument. With no arguments print `none`.",
     r'''if args.len() == 0 {
    print("none")
} else {
    let nums = [int(a) for a in args]
    let mut best = nums[0]
    for n in nums { if n < best { best = n } }
    print(best)
}
''',
     [dict(name="basic", args=["3", "9", "4"], inputs={}),
      dict(name="empty", args=[], inputs={}),
      dict(name="negatives", args=["5", "-7", "0"], inputs={})],
     _min_expect)

def _rev_args_expect(args, inputs):
    return ((" ".join(reversed(args)) + "\n") if args else "", None)

task("cli-06-reverse-args", "cli-tools", "easy", "Reverse argument order",
     "Print the arguments in reverse order, joined by single spaces, on one "
     "line. With no arguments print nothing.",
     JOIN + r'''
let mut rev: list<string> = []
for i in 0..args.len() { rev.push(args[args.len() - 1 - i]) }
if args.len() > 0 { print(join_space(rev)) }
''',
     [dict(name="basic", args=["alpha", "beta", "gamma"], inputs={}),
      dict(name="single", args=["only"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _rev_args_expect)

def _sort_asc_expect(args, inputs):
    ns = sorted(int(a) for a in args)
    return ((" ".join(str(x) for x in ns) + "\n") if ns else "", None)

task("cli-07-sort-args-asc", "cli-tools", "easy", "Sort integer arguments ascending",
     "Print the integer arguments sorted in ascending numeric order, joined "
     "by single spaces on one line. With no arguments print nothing.",
     JOIN + r'''
let mut nums = [int(a) for a in args]
nums = nums.sorted()
if nums.len() > 0 { print(join_space(nums)) }
''',
     [dict(name="basic", args=["5", "1", "4", "1"], inputs={}),
      dict(name="negative", args=["0", "-3", "7"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _sort_asc_expect,
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut nums: Vec<i64> = args.iter().map(|a| a.parse().unwrap()).collect();
    nums.sort();
    let parts: Vec<String> = nums.iter().map(|n| n.to_string()).collect();
    if !parts.is_empty() { println!("{}", parts.join(" ")); }
}
''')

def _sort_desc_expect(args, inputs):
    ns = sorted((int(a) for a in args), reverse=True)
    return ((" ".join(str(x) for x in ns) + "\n") if ns else "", None)

task("cli-08-sort-args-desc", "cli-tools", "easy", "Sort integer arguments descending",
     "Print the integer arguments sorted in descending numeric order, "
     "joined by single spaces on one line. With no arguments print nothing.",
     JOIN + r'''
let mut nums = [int(a) for a in args]
nums = nums.sorted()
nums = nums.reverse()
if nums.len() > 0 { print(join_space(nums)) }
''',
     [dict(name="basic", args=["5", "1", "4", "1"], inputs={}),
      dict(name="negative", args=["0", "-3", "7"], inputs={}),
      dict(name="single", args=["42"], inputs={})],
     _sort_desc_expect)

def _dedup_expect(args, inputs):
    seen = []
    for a in args:
        if a not in seen:
            seen.append(a)
    return ((" ".join(seen) + "\n") if seen else "", None)

task("cli-09-dedup-args", "cli-tools", "easy", "Deduplicate arguments preserving order",
     "Print the arguments with duplicates removed, keeping the first "
     "occurrence of each value, joined by single spaces on one line. "
     "With no arguments print nothing.",
     JOIN + r'''
let mut seen: list<string> = []
for a in args {
    if seen.contains(a) == false { seen.push(a) }
}
if seen.len() > 0 { print(join_space(seen)) }
''',
     [dict(name="basic", args=["b", "a", "b", "c", "a"], inputs={}),
      dict(name="all-same", args=["x", "x", "x"], inputs={}),
      dict(name="already-unique", args=["one", "two"], inputs={})],
     _dedup_expect)

def _upper_expect(args, inputs):
    return ((" ".join(a.upper() for a in args) + "\n") if args else "", None)

task("cli-10-upper-args", "cli-tools", "easy", "Uppercase arguments",
     "Print each argument in uppercase, joined by single spaces on one "
     "line. With no arguments print nothing.",
     r'''if args.len() > 0 {
    let mut out = args[0].upper()
    for i in 1..args.len() { out += " " + args[i].upper() }
    print(out)
}
''',
     [dict(name="basic", args=["hello", "World"], inputs={}),
      dict(name="mixed", args=["aBc", "DEF"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _upper_expect)

def _repeat_expect(args, inputs):
    word, n = args[0], int(args[1])
    return ((" ".join([word] * n) + "\n") if n > 0 else "", None)

task("cli-11-repeat-word", "cli-tools", "easy", "Repeat a word",
     "Arguments: a word and a count n. Print the word repeated n times, "
     "joined by single spaces, on one line. If n is 0 print nothing.",
     JOIN + r'''
let word = args[0]
let n = int(args[1])
let mut xs: list<string> = []
for _ in 0..n { xs.push(word) }
if n > 0 { print(join_space(xs)) }
''',
     [dict(name="basic", args=["ha", "3"], inputs={}),
      dict(name="once", args=["go", "1"], inputs={}),
      dict(name="zero", args=["go", "0"], inputs={})],
     _repeat_expect,
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let word = &args[0];
    let n: usize = args[1].parse().unwrap();
    let parts: Vec<&String> = vec![word; n];
    if n > 0 { println!("{}", parts.iter().map(|s| s.as_str()).collect::<Vec<_>>().join(" ")); }
}
''')

def _countdown_expect(args, inputs):
    n = int(args[0])
    return (out_lines(range(n, 0, -1)), None)

task("cli-12-countdown", "cli-tools", "easy", "Countdown lines",
     "Argument: an integer n. Print n, n-1, ..., 1, each on its own line. "
     "If n is 0 or negative, print nothing.",
     r'''let n = int(args[0])
let mut i = n
while i >= 1 {
    print(i)
    i -= 1
}
''',
     [dict(name="basic", args=["4"], inputs={}),
      dict(name="one", args=["1"], inputs={}),
      dict(name="zero", args=["0"], inputs={})],
     _countdown_expect,
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let mut i = n;
    while i >= 1 { println!("{}", i); i -= 1; }
}
''')

def _fib(n):
    a, b = 0, 1
    for _ in range(n):
        a, b = b, a + b
    return a

def _fib_args_expect(args, inputs):
    return ((" ".join(str(_fib(int(a))) for a in args) + "\n") if args else "", None)

task("cli-13-fib-args", "cli-tools", "medium", "Fibonacci of each argument",
     "For each integer argument n (n >= 0), print fib(n) with fib(0)=0, "
     "fib(1)=1. Results are joined by single spaces on one line. With no "
     "arguments print nothing.",
     JOIN + r'''
fn fib(n: int) -> int {
    let mut a = 0
    let mut b = 1
    for _ in 0..n {
        let t = a + b
        a = b
        b = t
    }
    return a
}
let mut out: list<int> = []
for a in args { out.push(fib(int(a))) }
if out.len() > 0 { print(join_space(out)) }
''',
     [dict(name="basic", args=["0", "1", "2", "5", "10"], inputs={}),
      dict(name="single", args=["15"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _fib_args_expect)

def _even_expect(args, inputs):
    ev = [int(a) for a in args if int(a) % 2 == 0]
    return ((" ".join(str(x) for x in ev) + "\n") if ev else "", None)

task("cli-14-even-filter", "cli-tools", "easy", "Filter even arguments",
     "Print the even integer arguments, in their original order, joined by "
     "single spaces on one line. If there are no even arguments (or none "
     "at all) print nothing.",
     JOIN + r'''
let mut out: list<int> = []
for a in args {
    let n = int(a)
    if n % 2 == 0 { out.push(n) }
}
if out.len() > 0 { print(join_space(out)) }
''',
     [dict(name="basic", args=["1", "2", "3", "4", "6"], inputs={}),
      dict(name="none-even", args=["1", "3", "5"], inputs={}),
      dict(name="negatives", args=["-4", "-3", "0"], inputs={})],
     _even_expect)

def _vowel_expect(args, inputs):
    text = " ".join(args)
    n = sum(1 for c in text if c.lower() in "aeiou")
    return (str(n) + "\n", None)

task("cli-15-vowel-count", "cli-tools", "easy", "Count vowels in arguments",
     "Join all arguments with single spaces into one text and print the "
     "number of vowels (a, e, i, o, u, case-insensitive) in it.",
     r'''let mut text = ""
for i in 0..args.len() {
    if i > 0 { text += " " }
    text += args[i]
}
let mut count = 0
for c in text.chars() {
    let lc = c.lower()
    if lc == "a" || lc == "e" || lc == "i" || lc == "o" || lc == "u" { count += 1 }
}
print(count)
''',
     [dict(name="basic", args=["hello", "world"], inputs={}),
      dict(name="no-vowels", args=["rhythm"], inputs={}),
      dict(name="upper", args=["AEIOU", "xyz"], inputs={})],
     _vowel_expect)

def _char_count_expect(args, inputs):
    ch, text = args[0], " ".join(args[1:])
    return (str(text.count(ch)) + "\n", None)

task("cli-16-char-count", "cli-tools", "easy", "Count character occurrences",
     "Arguments: a single character c, then the text as one or more words. "
     "Join the words after c with single spaces and print how many times "
     "c occurs in that text (0 if none).",
     r'''let needle = args[0]
let mut text = ""
for i in 1..args.len() {
    if i > 1 { text += " " }
    text += args[i]
}
let mut count = 0
for c in text.chars() { if c == needle { count += 1 } }
print(count)
''',
     [dict(name="basic", args=["l", "hello", "world"], inputs={}),
      dict(name="absent", args=["z", "hello"], inputs={}),
      dict(name="spaces", args=[" ", "a", "b", "c"], inputs={})],
     _char_count_expect)

def _title_expect(args, inputs):
    def t(w):
        return w[:1].upper() + w[1:].lower() if w else w
    return ((" ".join(t(a) for a in args) + "\n") if args else "", None)

task("cli-17-title-case", "cli-tools", "easy", "Title-case arguments",
     "Print each argument with its first character uppercased and the rest "
     "lowercased, joined by single spaces on one line. With no arguments "
     "print nothing.",
     r'''if args.len() > 0 {
    let mut out = ""
    for i in 0..args.len() {
        let w = args[i]
        let cs = w.chars()
        let mut t = ""
        if cs.len() > 0 {
            t += cs[0].upper()
            for j in 1..cs.len() { t += cs[j].lower() }
        }
        if i > 0 { out += " " }
        out += t
    }
    print(out)
}
''',
     [dict(name="basic", args=["hELLO", "wORLD"], inputs={}),
      dict(name="single-chars", args=["a", "B"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _title_expect)

def _slug_expect(args, inputs):
    text = " ".join(args).lower()
    out = "".join(c if (c.isalnum() and c.isascii()) or c == "-" else ("-" if c == " " else "") for c in text)
    return (out + "\n", None)

task("cli-18-slugify", "cli-tools", "medium", "Slugify arguments",
     "Join the arguments with single spaces, lowercase the result, replace "
     "every space with `-`, and delete every character that is not a "
     "lowercase ASCII letter, a digit, or `-`. Print the slug on one line.",
     r'''let mut text = ""
for i in 0..args.len() {
    if i > 0 { text += " " }
    text += args[i].lower()
}
let mut slug = ""
for c in text.chars() {
    if c == " " {
        slug += "-"
    } else if (c >= "a" && c <= "z") || (c >= "0" && c <= "9") || c == "-" {
        slug += c
    }
}
print(slug)
''',
     [dict(name="basic", args=["Hello", "World!"], inputs={}),
      dict(name="punct", args=["C++", "Rocks", "2024"], inputs={}),
      dict(name="spaces", args=["a", "b", "c"], inputs={})],
     _slug_expect)

def _join_with_expect(args, inputs):
    return (args[0].join(args[1:]) + "\n", None)

task("cli-19-join-with", "cli-tools", "easy", "Join with separator argument",
     "Arguments: a separator string s, then zero or more items. Print the "
     "items joined by s on one line. If there are no items, print an empty "
     "line.",
     r'''let sep = args[0]
let mut out = ""
for i in 1..args.len() {
    if i > 1 { out += sep }
    out += args[i]
}
print(out)
''',
     [dict(name="basic", args=["-", "a", "b", "c"], inputs={}),
      dict(name="none", args=["-"], inputs={}),
      dict(name="colon", args=[":", "x", "y"], inputs={})],
     _join_with_expect)

def _pad_expect(args, inputs):
    w = int(args[0])
    lines = []
    for a in args[1:]:
        lines.append(a.rjust(w))
    return (out_lines(lines), None)

task("cli-20-pad-numbers", "cli-tools", "medium", "Right-align numbers to a width",
     "Arguments: a width w, then integer values. Print each value on its "
     "own line, right-aligned in a field of width w by padding with "
     "leading spaces. Values at least w characters wide are printed "
     "unchanged. No values means no output.",
     r'''let w = int(args[0])
for i in 1..args.len() {
    let s = args[i]
    let mut pad = ""
    let mut n = w - s.len()
    while n > 0 {
        pad += " "
        n -= 1
    }
    print(pad + s)
}
''',
     [dict(name="basic", args=["5", "7", "42", "123"], inputs={}),
      dict(name="exact-width", args=["3", "100", "-5"], inputs={}),
      dict(name="none", args=["4"], inputs={})],
     _pad_expect)

# ============================================================ numerical

def _fib_expect(args, inputs):
    return (str(_fib(int(args[0]))) + "\n", None)

task("num-01-fib", "numerical-kernels", "easy", "Fibonacci number",
     "Argument: an integer n >= 0. Print fib(n) with fib(0)=0, fib(1)=1.",
     r'''fn fib(n: int) -> int {
    let mut a = 0
    let mut b = 1
    for _ in 0..n {
        let t = a + b
        a = b
        b = t
    }
    return a
}
print(fib(int(args[0])))
''',
     [dict(name="basic", args=["10"], inputs={}),
      dict(name="base", args=["0"], inputs={}),
      dict(name="larger", args=["25"], inputs={})],
     _fib_expect,
     python=r'''import sys
n = int(sys.argv[1])
a, b = 0, 1
for _ in range(n):
    a, b = b, a + b
print(a)
''',
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let (mut a, mut b): (i64, i64) = (0, 1);
    for _ in 0..n { let t = a + b; a = b; b = t; }
    println!("{}", a);
}
''')

task("num-02-factorial", "numerical-kernels", "easy", "Factorial",
     "Argument: an integer n >= 0. Print n! (0! is 1).",
     r'''let n = int(args[0])
let mut p = 1
for i in 2..n + 1 { p *= i }
print(p)
''',
     [dict(name="basic", args=["6"], inputs={}),
      dict(name="zero", args=["0"], inputs={}),
      dict(name="larger", args=["12"], inputs={})],
     lambda a, i: (str(__import__("math").factorial(int(a[0]))) + "\n", None))

def _gcd(a, b):
    a, b = abs(a), abs(b)
    while b:
        a, b = b, a % b
    return a

task("num-03-gcd", "numerical-kernels", "easy", "Greatest common divisor",
     "Arguments: two integers. Print gcd of the two values (always "
     "non-negative; gcd(0, 0) is 0).",
     r'''fn gcd(a0: int, b0: int) -> int {
    let mut a = if a0 < 0 { -a0 } else { a0 }
    let mut b = if b0 < 0 { -b0 } else { b0 }
    while b != 0 {
        let t = a % b
        a = b
        b = t
    }
    return a
}
print(gcd(int(args[0]), int(args[1])))
''',
     [dict(name="basic", args=["48", "36"], inputs={}),
      dict(name="coprime", args=["7", "13"], inputs={}),
      dict(name="with-zero", args=["0", "5"], inputs={}),
      dict(name="negatives", args=["-12", "18"], inputs={})],
     lambda a, i: (str(_gcd(int(a[0]), int(a[1]))) + "\n", None),
     python=r'''import math, sys
print(math.gcd(int(sys.argv[1]), int(sys.argv[2])))
''',
     rust=r'''use std::env;
fn gcd(mut a: i64, mut b: i64) -> i64 {
    a = a.abs(); b = b.abs();
    while b != 0 { let t = a % b; a = b; b = t; }
    a
}
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    println!("{}", gcd(args[0].parse().unwrap(), args[1].parse().unwrap()));
}
''')

def _lcm_expect(args, inputs):
    a, b = int(args[0]), int(args[1])
    v = 0 if a == 0 or b == 0 else abs(a * b) // _gcd(a, b)
    return (str(v) + "\n", None)

task("num-04-lcm", "numerical-kernels", "easy", "Least common multiple",
     "Arguments: two integers. Print lcm of the two values (non-negative; "
     "if either argument is 0 the result is 0).",
     r'''fn gcd(a0: int, b0: int) -> int {
    let mut a = if a0 < 0 { -a0 } else { a0 }
    let mut b = if b0 < 0 { -b0 } else { b0 }
    while b != 0 {
        let t = a % b
        a = b
        b = t
    }
    return a
}
let x = int(args[0])
let y = int(args[1])
if x == 0 || y == 0 {
    print(0)
} else {
    let g = gcd(x, y)
    let prod = if x * y < 0 { -(x * y) } else { x * y }
    print(prod / g)
}
''',
     [dict(name="basic", args=["4", "6"], inputs={}),
      dict(name="coprime", args=["7", "13"], inputs={}),
      dict(name="with-zero", args=["0", "5"], inputs={})],
     _lcm_expect)

def _is_prime(n):
    if n < 2:
        return False
    d = 2
    while d * d <= n:
        if n % d == 0:
            return False
        d += 1
    return True

task("num-05-is-prime", "numerical-kernels", "easy", "Primality test",
     "Argument: an integer n. Print `true` if n is prime, otherwise "
     "`false`. Integers below 2 are not prime.",
     r'''let n = int(args[0])
let mut prime = n >= 2
var d = 2
while d * d <= n {
    if n % d == 0 { prime = false }
    d += 1
}
print(prime)
'''.replace("var d", "let mut d"),
     [dict(name="prime", args=["29"], inputs={}),
      dict(name="composite", args=["28"], inputs={}),
      dict(name="one", args=["1"], inputs={}),
      dict(name="two", args=["2"], inputs={})],
     lambda a, i: (b(_is_prime(int(a[0]))) + "\n", None),
     python=r'''import sys
n = int(sys.argv[1])
p = n >= 2 and all(n % d for d in range(2, int(n ** 0.5) + 1))
print(str(p).lower())
''',
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let mut p = n >= 2;
    let mut d = 2;
    while d * d <= n { if n % d == 0 { p = false; } d += 1; }
    println!("{}", p);
}
''')

task("num-06-primes-upto", "numerical-kernels", "medium", "All primes up to n",
     "Argument: an integer n. Print every prime <= n in ascending order, "
     "joined by single spaces on one line. If n < 2 print nothing.",
     JOIN + r'''
fn is_prime(n: int) -> bool {
    if n < 2 { return false }
    let mut d = 2
    while d * d <= n {
        if n % d == 0 { return false }
        d += 1
    }
    return true
}
let n = int(args[0])
let mut out: list<int> = []
for i in 2..n + 1 {
    if is_prime(i) { out.push(i) }
}
if out.len() > 0 { print(join_space(out)) }
''',
     [dict(name="basic", args=["20"], inputs={}),
      dict(name="small", args=["2"], inputs={}),
      dict(name="below-two", args=["1"], inputs={})],
     lambda a, i: ((" ".join(str(x) for x in range(2, int(a[0]) + 1) if _is_prime(x)) + "\n") if int(a[0]) >= 2 else "", None))

task("num-07-sum-to-n", "numerical-kernels", "easy", "Sum 1 through n",
     "Argument: an integer n >= 0. Print 1 + 2 + ... + n (0 when n is 0).",
     r'''let n = int(args[0])
let mut total = 0
for i in 1..n + 1 { total += i }
print(total)
''',
     [dict(name="basic", args=["100"], inputs={}),
      dict(name="zero", args=["0"], inputs={}),
      dict(name="one", args=["1"], inputs={})],
     lambda a, i: (str(int(a[0]) * (int(a[0]) + 1) // 2) + "\n", None),
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    println!("{}", n * (n + 1) / 2);
}
''')

task("num-08-sum-squares", "numerical-kernels", "easy", "Sum of squares 1..n",
     "Argument: an integer n >= 0. Print 1^2 + 2^2 + ... + n^2.",
     r'''let n = int(args[0])
let mut total = 0
for i in 1..n + 1 { total += i * i }
print(total)
''',
     [dict(name="basic", args=["10"], inputs={}),
      dict(name="zero", args=["0"], inputs={}),
      dict(name="five", args=["5"], inputs={})],
     lambda a, i: (str(sum(x * x for x in range(1, int(a[0]) + 1))) + "\n", None))

def _pow_expect(args, inputs):
    return (str(int(args[0]) ** int(args[1])) + "\n", None)

task("num-09-power", "numerical-kernels", "easy", "Integer power",
     "Arguments: a base integer and an exponent integer >= 0. Print "
     "base^exponent. Note 0^0 is defined as 1 for this task.",
     r'''let base = int(args[0])
let exp = int(args[1])
let mut p = 1
for _ in 0..exp { p *= base }
print(p)
''',
     [dict(name="basic", args=["2", "10"], inputs={}),
      dict(name="zero-exp", args=["7", "0"], inputs={}),
      dict(name="negative-base", args=["-3", "3"], inputs={})],
     _pow_expect,
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let base: i64 = args[0].parse().unwrap();
    let exp: u32 = args[1].parse().unwrap();
    println!("{}", base.pow(exp));
}
''')

task("num-10-digit-sum", "numerical-kernels", "easy", "Sum of decimal digits",
     "Argument: an integer (may be negative). Print the sum of the decimal "
     "digits of its absolute value.",
     r'''let mut n = int(args[0])
if n < 0 { n = -n }
let mut total = 0
while n > 0 {
    total += n % 10
    n = n / 10
}
print(total)
''',
     [dict(name="basic", args=["12345"], inputs={}),
      dict(name="negative", args=["-907"], inputs={}),
      dict(name="zero", args=["0"], inputs={})],
     lambda a, i: (str(sum(int(c) for c in str(abs(int(a[0]))))) + "\n", None),
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut n: i64 = args[0].parse::<i64>().unwrap().abs();
    let mut total = 0;
    while n > 0 { total += n % 10; n /= 10; }
    println!("{}", total);
}
''')

task("num-11-reverse-digits", "numerical-kernels", "easy", "Reverse decimal digits",
     "Argument: an integer (may be negative). Print the decimal reversal "
     "of its absolute value as an integer (leading zeros of the reversal "
     "disappear, e.g. 120 -> 21).",
     r'''let mut n = int(args[0])
if n < 0 { n = -n }
let mut rev = 0
while n > 0 {
    rev = rev * 10 + n % 10
    n = n / 10
}
print(rev)
''',
     [dict(name="basic", args=["1234"], inputs={}),
      dict(name="trailing-zero", args=["120"], inputs={}),
      dict(name="negative", args=["-45"], inputs={})],
     lambda a, i: (str(int(str(abs(int(a[0])))[::-1])) + "\n", None))

def _collatz_expect(args, inputs):
    n = int(args[0])
    steps = 0
    while n != 1:
        n = n // 2 if n % 2 == 0 else 3 * n + 1
        steps += 1
    return (str(steps) + "\n", None)

task("num-12-collatz-steps", "numerical-kernels", "medium", "Collatz steps",
     "Argument: an integer n >= 1. Print the number of Collatz steps to "
     "reach 1 (even: n/2, odd: 3n+1). n=1 needs 0 steps.",
     r'''let mut n = int(args[0])
let mut steps = 0
while n != 1 {
    if n % 2 == 0 { n = n / 2 } else { n = 3 * n + 1 }
    steps += 1
}
print(steps)
''',
     [dict(name="basic", args=["6"], inputs={}),
      dict(name="one", args=["1"], inputs={}),
      dict(name="larger", args=["27"], inputs={})],
     _collatz_expect)

def _circle_expect(args, inputs):
    import math
    r = float(args[0])
    return (repr(math.pi * r * r) + "\n", None)

task("num-13-circle-area", "numerical-kernels", "easy", "Circle area",
     "Argument: a floating-point radius r >= 0. Print pi * r^2. The "
     "checker compares floating-point results with tolerance 1e-6, so any "
     "standard decimal formatting is acceptable.",
     r'''import "math"
let r = float(args[0])
print(math.pi * r * r)
''',
     [dict(name="unit", args=["1.0"], inputs={}),
      dict(name="basic", args=["2.5"], inputs={}),
      dict(name="zero", args=["0.0"], inputs={})],
     _circle_expect, float_tol=1e-6)

def _hypot_expect(args, inputs):
    import math
    a, b = float(args[0]), float(args[1])
    return (repr(math.hypot(a, b)) + "\n", None)

task("num-14-hypotenuse", "numerical-kernels", "easy", "Hypotenuse length",
     "Arguments: two floating-point legs a and b. Print sqrt(a^2 + b^2). "
     "Tolerance 1e-6.",
     r'''import "math"
let a = float(args[0])
let b = float(args[1])
print(math.sqrt(a * a + b * b))
''',
     [dict(name="pythagorean", args=["3.0", "4.0"], inputs={}),
      dict(name="unit", args=["1.0", "1.0"], inputs={}),
      dict(name="zero-leg", args=["0.0", "5.0"], inputs={})],
     _hypot_expect, float_tol=1e-6)

def _quad_expect(args, inputs):
    import math
    a, b, c = (float(x) for x in args[:3])
    d = math.sqrt(b * b - 4 * a * c)
    r1 = (-b + d) / (2 * a)
    r2 = (-b - d) / (2 * a)
    hi, lo = max(r1, r2), min(r1, r2)
    return (f"{hi!r} {lo!r}\n", None)

task("num-15-quadratic-roots", "numerical-kernels", "medium", "Quadratic roots",
     "Arguments: floats a, b, c with a != 0 and discriminant >= 0 (real "
     "roots guaranteed). Print both roots separated by a single space, "
     "larger first. Tolerance 1e-6.",
     r'''import "math"
let a = float(args[0])
let b = float(args[1])
let c = float(args[2])
let d = math.sqrt(b * b - 4.0 * a * c)
let r1 = (-b + d) / (2.0 * a)
let r2 = (-b - d) / (2.0 * a)
if r1 >= r2 {
    print("${r1} ${r2}")
} else {
    print("${r2} ${r1}")
}
''',
     [dict(name="two-roots", args=["1.0", "-3.0", "2.0"], inputs={}),
      dict(name="double-root", args=["1.0", "-2.0", "1.0"], inputs={}),
      dict(name="negative-roots", args=["2.0", "3.0", "-2.0"], inputs={})],
     _quad_expect, float_tol=1e-6)

def _mean_expect(args, inputs):
    xs = [float(a) for a in args]
    return (repr(sum(xs) / len(xs)) + "\n", None)

task("num-16-mean", "numerical-kernels", "easy", "Arithmetic mean",
     "Arguments: one or more floating-point numbers. Print their "
     "arithmetic mean. Tolerance 1e-6.",
     r'''let mut total = 0.0
for a in args { total += float(a) }
print(total / float(args.len()))
''',
     [dict(name="basic", args=["1.0", "2.0", "3.0", "4.0"], inputs={}),
      dict(name="single", args=["2.5"], inputs={}),
      dict(name="with-negatives", args=["-2.0", "2.0"], inputs={})],
     _mean_expect, float_tol=1e-6,
     python=r'''import sys
xs = [float(a) for a in sys.argv[1:]]
print(sum(xs) / len(xs))
''')

def _median_expect(args, inputs):
    xs = sorted(int(a) for a in args)
    return (str(xs[len(xs) // 2]) + "\n", None)

task("num-17-median", "numerical-kernels", "easy", "Median of integers",
     "Arguments: an odd number of integers (at least one). Print the "
     "median (middle value after sorting).",
     JOIN + r'''
let mut nums = [int(a) for a in args]
nums = nums.sorted()
print(nums[nums.len() / 2])
''',
     [dict(name="basic", args=["5", "1", "3"], inputs={}),
      dict(name="single", args=["42"], inputs={}),
      dict(name="even-values", args=["9", "2", "7", "4", "1"], inputs={})],
     _median_expect)

def _stddev_expect(args, inputs):
    import math
    xs = [float(a) for a in args]
    m = sum(xs) / len(xs)
    return (repr(math.sqrt(sum((x - m) ** 2 for x in xs) / len(xs))) + "\n", None)

task("num-18-population-stddev", "numerical-kernels", "medium", "Population standard deviation",
     "Arguments: one or more floats. Print the population standard "
     "deviation (divide by N, not N-1). Tolerance 1e-6.",
     r'''import "math"
let mut total = 0.0
for a in args { total += float(a) }
let mean = total / float(args.len())
let mut acc = 0.0
for a in args {
    let d = float(a) - mean
    acc += d * d
}
print(math.sqrt(acc / float(args.len())))
''',
     [dict(name="basic", args=["2.0", "4.0", "4.0", "4.0", "5.0", "5.0", "7.0", "9.0"], inputs={}),
      dict(name="constant", args=["3.0", "3.0", "3.0"], inputs={}),
      dict(name="single", args=["10.0"], inputs={})],
     _stddev_expect, float_tol=1e-6)

task("num-19-triangle-area", "numerical-kernels", "easy", "Triangle area",
     "Arguments: floats base and height. Print 0.5 * base * height. "
     "Tolerance 1e-6.",
     r'''let base = float(args[0])
let height = float(args[1])
print(0.5 * base * height)
''',
     [dict(name="basic", args=["6.0", "4.0"], inputs={}),
      dict(name="fractional", args=["2.5", "3.0"], inputs={}),
      dict(name="zero", args=["0.0", "9.0"], inputs={})],
     lambda a, i: (repr(0.5 * float(a[0]) * float(a[1])) + "\n", None),
     float_tol=1e-6)

def _c2f_expect(args, inputs):
    return (out_lines(repr(float(a) * 9.0 / 5.0 + 32.0) for a in args), None)

task("num-20-celsius-to-fahrenheit", "numerical-kernels", "easy", "Celsius to Fahrenheit",
     "Arguments: floating-point temperatures in Celsius. For each, print "
     "the Fahrenheit value (C * 9/5 + 32) on its own line, in order. "
     "Tolerance 1e-6 per value.",
     r'''for a in args {
    let c = float(a)
    print(c * 9.0 / 5.0 + 32.0)
}
''',
     [dict(name="basic", args=["0.0", "100.0", "37.0"], inputs={}),
      dict(name="negative", args=["-40.0"], inputs={}),
      dict(name="fractional", args=["22.5"], inputs={})],
     _c2f_expect, float_tol=1e-6)

# =========================================================== file tasks

def _file_task(tid, diff, title, spec, body, cases, expect, pybody, ftol=None):
    task(tid, "file-processing", diff, title, spec, LINES_FN + body, cases,
         expect, python=pybody, interface="file", float_tol=ftol)

_file_task("file-01-line-count", "easy", "Count lines in a file",
    "Read `input.txt` and print the number of lines. An empty file has 0 "
    "lines; a trailing newline after the last line does not add a line.",
    r'''
print(input_lines().len())
''',
    [dict(name="basic", args=[], inputs={"input.txt": "alpha\nbeta\ngamma\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""}),
     dict(name="no-trailing", args=[], inputs={"input.txt": "one\ntwo"})],
    lambda a, i: (str(len(lines_of(i["input.txt"]))) + "\n", None),
    "print(sum(1 for _ in open('input.txt').read().splitlines()))\n")

_file_task("file-02-word-count", "easy", "Count words in a file",
    "Read `input.txt` and print the total number of words, where words are "
    "separated by spaces (runs of spaces count as one separator; empty "
    "tokens do not count).",
    r'''
let mut total = 0
for line in input_lines() {
    for w in line.split(" ") {
        if w != "" { total += 1 }
    }
}
print(total)
''',
    [dict(name="basic", args=[], inputs={"input.txt": "hello world\nfoo bar baz\n"}),
     dict(name="extra-spaces", args=[], inputs={"input.txt": "a  b   c\n\n d \n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (str(sum(1 for ln in lines_of(i["input.txt"]) for w in ln.split(" ") if w)) + "\n", None),
    "print(sum(1 for ln in open('input.txt').read().splitlines() for w in ln.split(' ') if w))\n")

_file_task("file-03-uppercase-lines", "easy", "Uppercase every line",
    "Read `input.txt` and print each line in uppercase, preserving line "
    "order and count (empty lines stay empty).",
    r'''
for line in input_lines() { print(line.upper()) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "hello\nWorld\n"}),
     dict(name="with-blank", args=[], inputs={"input.txt": "a\n\nb\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(ln.upper() for ln in lines_of(i["input.txt"])), None),
    "for ln in open('input.txt').read().splitlines(): print(ln.upper())\n")

_file_task("file-04-filter-contains", "easy", "Filter lines containing a substring",
    "Argument: a needle string. Read `input.txt` and print each line that "
    "contains the needle as a substring (case-sensitive), in order.",
    r'''
let needle = args[0]
for line in input_lines() {
    if line.contains(needle) { print(line) }
}
''',
    [dict(name="basic", args=["error"], inputs={"input.txt": "ok start\nerror here\nall good\nanother error!\n"}),
     dict(name="no-match", args=["zzz"], inputs={"input.txt": "alpha\nbeta\n"}),
     dict(name="empty-file", args=["x"], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(ln for ln in lines_of(i["input.txt"]) if a[0] in ln), None),
    "import sys\nfor ln in open('input.txt').read().splitlines():\n    if sys.argv[1] in ln: print(ln)\n")

_file_task("file-05-sort-lines", "easy", "Sort lines ascending",
    "Read `input.txt` and print the lines sorted in ascending "
    "lexicographic (string) order.",
    r'''
let mut ls = input_lines()
ls = ls.sorted()
for line in ls { print(line) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "banana\napple\ncherry\n"}),
     dict(name="already-sorted", args=[], inputs={"input.txt": "a\nb\nc\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(sorted(lines_of(i["input.txt"]))), None),
    "for ln in sorted(open('input.txt').read().splitlines()): print(ln)\n")

_file_task("file-06-sort-lines-desc", "easy", "Sort lines descending",
    "Read `input.txt` and print the lines sorted in descending "
    "lexicographic order.",
    r'''
let mut ls = input_lines()
ls = ls.sorted()
ls = ls.reverse()
for line in ls { print(line) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "banana\napple\ncherry\n"}),
     dict(name="duplicates", args=[], inputs={"input.txt": "b\na\nb\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(sorted(lines_of(i["input.txt"]), reverse=True)), None),
    "for ln in sorted(open('input.txt').read().splitlines(), reverse=True): print(ln)\n")

_file_task("file-07-dedup-lines", "easy", "Remove duplicate lines",
    "Read `input.txt` and print the lines with duplicates removed, keeping "
    "the first occurrence of each line, in original order.",
    r'''
let mut seen: list<string> = []
for line in input_lines() {
    if seen.contains(line) == false {
        seen.push(line)
        print(line)
    }
}
''',
    [dict(name="basic", args=[], inputs={"input.txt": "a\nb\na\nc\nb\n"}),
     dict(name="all-same", args=[], inputs={"input.txt": "x\nx\nx\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(dict.fromkeys(lines_of(i["input.txt"]))), None),
    "seen = []\nfor ln in open('input.txt').read().splitlines():\n    if ln not in seen:\n        seen.append(ln); print(ln)\n")

_file_task("file-08-reverse-line-order", "easy", "Reverse line order",
    "Read `input.txt` and print the lines in reverse order.",
    r'''
let ls = input_lines()
for i in 0..ls.len() { print(ls[ls.len() - 1 - i]) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "one\ntwo\nthree\n"}),
     dict(name="single", args=[], inputs={"input.txt": "only\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(reversed(lines_of(i["input.txt"]))), None),
    "for ln in reversed(open('input.txt').read().splitlines()): print(ln)\n")

_file_task("file-09-reverse-each-line", "easy", "Reverse each line's characters",
    "Read `input.txt` and print each line with its characters reversed, "
    "preserving line order.",
    r'''
import "strings"
for line in input_lines() { print(strings.reverse(line)) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "abc\nde\n"}),
     dict(name="with-space", args=[], inputs={"input.txt": "a b\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(ln[::-1] for ln in lines_of(i["input.txt"])), None),
    "for ln in open('input.txt').read().splitlines(): print(ln[::-1])\n")

_file_task("file-10-sum-file-numbers", "easy", "Sum numbers in a file",
    "Read `input.txt`: each non-empty line is an integer. Print the sum "
    "of all integers (empty lines are ignored).",
    r'''
let mut total = 0
for line in input_lines() {
    if line != "" { total += int(line.trim()) }
}
print(total)
''',
    [dict(name="basic", args=[], inputs={"input.txt": "10\n20\n12\n"}),
     dict(name="with-blanks", args=[], inputs={"input.txt": "5\n\n-3\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (str(sum(int(ln.strip()) for ln in lines_of(i["input.txt"]) if ln.strip())) + "\n", None),
    "print(sum(int(ln) for ln in open('input.txt').read().splitlines() if ln.strip()))\n",
    )

_file_task("file-11-average-file-numbers", "medium", "Average numbers in a file",
    "Read `input.txt`: each non-empty line is a floating-point number. "
    "Print the arithmetic mean of all numbers. At least one number is "
    "guaranteed. Tolerance 1e-6.",
    r'''
let mut total = 0.0
let mut count = 0
for line in input_lines() {
    if line.trim() != "" {
        total += float(line.trim())
        count += 1
    }
}
print(total / float(count))
''',
    [dict(name="basic", args=[], inputs={"input.txt": "1.0\n2.0\n3.0\n4.0\n"}),
     dict(name="integers", args=[], inputs={"input.txt": "10\n20\n"}),
     dict(name="with-blank", args=[], inputs={"input.txt": "2.5\n\n7.5\n"})],
    lambda a, i: (repr(sum(float(ln) for ln in lines_of(i["input.txt"]) if ln.strip()) / max(1, sum(1 for ln in lines_of(i["input.txt"]) if ln.strip()))) + "\n", None),
    "xs = [float(ln) for ln in open('input.txt').read().splitlines() if ln.strip()]\nprint(sum(xs) / len(xs))\n",
    ftol=1e-6)

_file_task("file-12-skip-blank-lines", "easy", "Skip blank lines",
    "Read `input.txt` and print each non-empty line (lines that are "
    "exactly empty string), in order.",
    r'''
for line in input_lines() {
    if line != "" { print(line) }
}
''',
    [dict(name="basic", args=[], inputs={"input.txt": "a\n\nb\n\n\nc\n"}),
     dict(name="all-blank", args=[], inputs={"input.txt": "\n\n"}),
     dict(name="no-blanks", args=[], inputs={"input.txt": "x\ny\n"})],
    lambda a, i: (out_lines(ln for ln in lines_of(i["input.txt"]) if ln != ""), None),
    "for ln in open('input.txt').read().splitlines():\n    if ln: print(ln)\n")

_file_task("file-13-trim-lines", "easy", "Trim whitespace from lines",
    "Read `input.txt` and print each line with leading and trailing "
    "spaces removed.",
    r'''
for line in input_lines() { print(line.trim()) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "  hello  \n\tworld \n"}),
     dict(name="already-trim", args=[], inputs={"input.txt": "clean\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines(ln.strip(" \t") for ln in lines_of(i["input.txt"])), None),
    "for ln in open('input.txt').read().splitlines(): print(ln.strip())\n")

_file_task("file-14-number-lines", "easy", "Number the lines",
    "Read `input.txt` and print each line prefixed with its 1-based line "
    "number followed by `: `, e.g. `1: hello`.",
    r'''
let ls = input_lines()
for i in 0..ls.len() { print("${i + 1}: ${ls[i]}") }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "first\nsecond\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""}),
     dict(name="blank-line", args=[], inputs={"input.txt": "a\n\nb\n"})],
    lambda a, i: (out_lines(f"{n + 1}: {ln}" for n, ln in enumerate(lines_of(i["input.txt"]))), None),
    "for n, ln in enumerate(open('input.txt').read().splitlines(), 1): print(f'{n}: {ln}')\n")

_file_task("file-15-count-nonempty", "easy", "Count non-empty lines",
    "Read `input.txt` and print how many lines are non-empty (not the "
    "empty string).",
    r'''
let mut count = 0
for line in input_lines() {
    if line != "" { count += 1 }
}
print(count)
''',
    [dict(name="basic", args=[], inputs={"input.txt": "a\n\nb\n\nc\n"}),
     dict(name="all-blank", args=[], inputs={"input.txt": "\n\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (str(sum(1 for ln in lines_of(i["input.txt"]) if ln != "")) + "\n", None),
    "print(sum(1 for ln in open('input.txt').read().splitlines() if ln))\n")

_file_task("file-16-first-n-lines", "easy", "Print first n lines",
    "Argument: an integer n >= 0. Read `input.txt` and print its first n "
    "lines (all of them if the file has fewer than n).",
    r'''
let n = int(args[0])
let ls = input_lines()
let limit = if n < ls.len() { n } else { ls.len() }
for i in 0..limit { print(ls[i]) }
''',
    [dict(name="basic", args=["2"], inputs={"input.txt": "a\nb\nc\nd\n"}),
     dict(name="more-than-file", args=["10"], inputs={"input.txt": "a\nb\n"}),
     dict(name="zero", args=["0"], inputs={"input.txt": "a\nb\n"})],
    lambda a, i: (out_lines(lines_of(i["input.txt"])[:int(a[0])]), None),
    "import sys\nfor ln in open('input.txt').read().splitlines()[:int(sys.argv[1])]: print(ln)\n")

_file_task("file-17-last-n-lines", "easy", "Print last n lines",
    "Argument: an integer n >= 0. Read `input.txt` and print its last n "
    "lines, in original order (all of them if the file has fewer than n).",
    r'''
let n = int(args[0])
let ls = input_lines()
let mut start = ls.len() - n
if start < 0 { start = 0 }
for i in start..ls.len() { print(ls[i]) }
''',
    [dict(name="basic", args=["2"], inputs={"input.txt": "a\nb\nc\nd\n"}),
     dict(name="more-than-file", args=["10"], inputs={"input.txt": "a\nb\n"}),
     dict(name="zero", args=["0"], inputs={"input.txt": "a\nb\n"})],
    lambda a, i: (out_lines(lines_of(i["input.txt"])[-int(a[0]):] if int(a[0]) > 0 else []), None),
    "import sys\nls = open('input.txt').read().splitlines()\nn = int(sys.argv[1])\nfor ln in (ls[-n:] if n else []): print(ln)\n")

_file_task("file-18-longest-line", "easy", "Print the longest line",
    "Read `input.txt` and print the longest line (by character count). "
    "If several lines tie, print the first. An empty file prints nothing.",
    r'''
let mut best = ""
let mut first = true
for line in input_lines() {
    if first || line.len() > best.len() {
        best = line
        first = false
    }
}
if first == false { print(best) }
''',
    [dict(name="basic", args=[], inputs={"input.txt": "short\nlonger line\nmid\n"}),
     dict(name="tie-first", args=[], inputs={"input.txt": "ab\ncd\na\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (out_lines([max(lines_of(i["input.txt"]), key=len)] if lines_of(i["input.txt"]) else []), None),
    "ls = open('input.txt').read().splitlines()\nprint(max(ls, key=len) if ls else '', end='\\n' if ls else '')\n")

_file_task("file-19-upper-output-file", "easy", "Write uppercased file",
    "Read `input.txt`, uppercase every line, and write the result to "
    "`output.txt` (lines joined by newlines, with a trailing newline if "
    "there is at least one line). Print nothing to stdout.",
    r'''
let ls = input_lines()
let mut content = ""
for line in ls { content += line.upper() + "\n" }
io.write_file("output.txt", content)
''',
    [dict(name="basic", args=[], inputs={"input.txt": "hello\nWorld\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""}),
     dict(name="blank-line", args=[], inputs={"input.txt": "a\n\nb\n"})],
    lambda a, i: ("", {"output.txt": out_lines(ln.upper() for ln in lines_of(i["input.txt"]))}),
    "ls = open('input.txt').read().splitlines()\nopen('output.txt', 'w').write(''.join(ln.upper() + '\\n' for ln in ls))\n")

_file_task("file-20-csv-sum-column", "medium", "Sum a CSV column",
    "Read `input.txt` in CSV-like format: each line is `name,value` where "
    "value is an integer and name contains no comma. Print the sum of all "
    "value fields. (Empty lines are ignored.)",
    r'''
let mut total = 0
for line in input_lines() {
    if line == "" { continue }
    let parts = line.split(",")
    total += int(parts[1].trim())
}
print(total)
''',
    [dict(name="basic", args=[], inputs={"input.txt": "apples,10\nbananas,25\npears,5\n"}),
     dict(name="negatives", args=[], inputs={"input.txt": "a,-3\nb,7\n"}),
     dict(name="empty", args=[], inputs={"input.txt": ""})],
    lambda a, i: (str(sum(int(ln.split(",")[1]) for ln in lines_of(i["input.txt"]) if ln)) + "\n", None),
    "import csv\nprint(sum(int(r[1]) for r in csv.reader(open('input.txt')) if r))\n")

# ====================================================== data structures

def _rpn_expect(args, inputs):
    st = []
    for t in args:
        if t == "+": st.append(st.pop(-2) + st.pop())
        elif t == "-": b2 = st.pop(); st.append(st.pop() - b2)
        elif t == "*": st.append(st.pop(-2) * st.pop())
        elif t == "/":
            b2 = st.pop(); a2 = st.pop()
            st.append(int(a2 / b2) if (a2 % b2 == 0 or (a2 < 0) == (b2 < 0)) else -((-a2) // b2 if a2 < 0 else a2 // b2) if False else int(a2 / b2))
        else: st.append(int(t))
    return (str(st[0]) + "\n", None)

def _rpn_py():
    return ("def _div(a, b):\n    q = abs(a) // abs(b)\n    return q if (a < 0) == (b < 0) else -q\n"
            "import sys\nst = []\nfor t in sys.argv[1:]:\n"
            "    if t == '+': b = st.pop(); st.append(st.pop() + b)\n"
            "    elif t == '-': b = st.pop(); st.append(st.pop() - b)\n"
            "    elif t == '*': b = st.pop(); st.append(st.pop() * b)\n"
            "    elif t == '/': b = st.pop(); st.append(_div(st.pop(), b))\n"
            "    else: st.append(int(t))\nprint(st[0])\n")

task("ds-01-rpn-eval", "data-structures", "medium", "Evaluate RPN expression",
     "Arguments are a reverse Polish notation expression: integer tokens "
     "and the operators `+ - * /`. Integer division truncates toward "
     "zero. Print the final result as one integer. The expression is "
     "well-formed and never divides by zero.",
     r'''let mut stack: list<int> = []
for tok in args {
    if tok == "+" {
        let b = stack.pop()
        let a = stack.pop()
        stack.push(a + b)
    } else if tok == "-" {
        let b = stack.pop()
        let a = stack.pop()
        stack.push(a - b)
    } else if tok == "*" {
        let b = stack.pop()
        let a = stack.pop()
        stack.push(a * b)
    } else if tok == "/" {
        let b = stack.pop()
        let a = stack.pop()
        stack.push(a / b)
    } else {
        stack.push(int(tok))
    }
}
print(stack[0])
''',
     [dict(name="basic", args=["2", "3", "+", "4", "*"], inputs={}),
      dict(name="sub-div", args=["10", "3", "/", "2", "-"], inputs={}),
      dict(name="single", args=["42"], inputs={}),
      dict(name="negative-div", args=["-7", "2", "/"], inputs={})],
     _rpn_expect, python=_rpn_py())

task("ds-02-paren-balance", "data-structures", "easy", "Balanced parentheses",
     "Argument: a single string (first argument; ignore extras). Print "
     "`true` if its parentheses `()` are balanced and correctly nested, "
     "otherwise `false`. Non-parenthesis characters are ignored.",
     r'''let text = args[0]
let mut depth = 0
let mut ok = true
for c in text.chars() {
    if c == "(" { depth += 1 }
    if c == ")" {
        depth -= 1
        if depth < 0 { ok = false }
    }
}
print(ok && depth == 0)
''',
     [dict(name="balanced", args=["(a+(b*c))"], inputs={}),
      dict(name="unbalanced", args=["((1+2)"], inputs={}),
      dict(name="wrong-order", args=[")("], inputs={}),
      dict(name="empty-parens", args=["()"], inputs={})],
     lambda a, i: (b(_paren_bal(a[0])) + "\n", None))

def _paren_bal(s):
    d = 0
    for ch in s:
        if ch == "(":
            d += 1
        elif ch == ")":
            d -= 1
            if d < 0:
                return False
    return d == 0

def _bracket_bal(s):
    pairs = {")": "(", "]": "[", "}": "{"}
    st = []
    for ch in s:
        if ch in "([{":
            st.append(ch)
        elif ch in ")]}":
            if not st or st.pop() != pairs[ch]:
                return False
    return not st

task("ds-03-bracket-balance", "data-structures", "medium", "Balanced brackets",
     "Argument: a single string (first argument). Print `true` if the "
     "brackets (), [] and {} are balanced and correctly nested, "
     "otherwise `false`. Other characters are ignored.",
     r'''let text = args[0]
let mut stack: list<string> = []
let mut ok = true
for c in text.chars() {
    if c == "(" || c == "[" || c == "{" {
        stack.push(c)
    } else if c == ")" || c == "]" || c == "}" {
        if stack.len() == 0 {
            ok = false
        } else {
            let top = stack.pop()
            if c == ")" && top != "(" { ok = false }
            if c == "]" && top != "[" { ok = false }
            if c == "}" && top != "{" { ok = false }
        }
    }
}
print(ok && stack.len() == 0)
''',
     [dict(name="balanced", args=["{[()]}"], inputs={}),
      dict(name="mismatch", args=["([)]"], inputs={}),
      dict(name="with-text", args=["a{b[c]d}e"], inputs={}),
      dict(name="unclosed", args=["(([]"], inputs={})],
     lambda a, i: (b(_bracket_bal(a[0])) + "\n", None),
     python=r'''import sys
pairs = {")": "(", "]": "[", "}": "{"}
st = []
ok = True
for ch in sys.argv[1]:
    if ch in "([{": st.append(ch)
    elif ch in ")]}":
        if not st or st.pop() != pairs[ch]: ok = False
print(str(ok and not st).lower())
''')

def _rle_enc_expect(args, inputs):
    s = args[0]
    out = []
    i = 0
    while i < len(s):
        j = i
        while j < len(s) and s[j] == s[i]:
            j += 1
        out.append(f"{s[i]}{j - i}")
        i = j
    return ("".join(out) + "\n", None)

task("ds-04-rle-encode", "data-structures", "medium", "Run-length encode",
     "Argument: a single non-empty string without spaces or digits. "
     "Print its run-length encoding: each maximal run of the same "
     "character as the character followed by the run length, e.g. "
     "`aaabbc` -> `a3b2c1`.",
     r'''let text = args[0]
let cs = text.chars()
let mut out = ""
let mut i = 0
while i < cs.len() {
    let mut j = i + 1
    while j < cs.len() && cs[j] == cs[i] { j += 1 }
    out += cs[i] + str(j - i)
    i = j
}
print(out)
''',
     [dict(name="basic", args=["aaabbc"], inputs={}),
      dict(name="single-runs", args=["abc"], inputs={}),
      dict(name="long-run", args=["aaaaaaaaaa"], inputs={})],
     _rle_enc_expect,
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let cs: Vec<char> = args[0].chars().collect();
    let mut out = String::new();
    let mut i = 0;
    while i < cs.len() {
        let mut j = i + 1;
        while j < cs.len() && cs[j] == cs[i] { j += 1; }
        out.push_str(&format!("{}{}", cs[i], j - i));
        i = j;
    }
    println!("{}", out);
}
''')

def _rle_dec_expect(args, inputs):
    s = args[0]
    out = []
    i = 0
    while i < len(s):
        ch = s[i]
        i += 1
        n = 0
        while i < len(s) and s[i].isdigit():
            n = n * 10 + int(s[i])
            i += 1
        out.append(ch * n)
    return ("".join(out) + "\n", None)

task("ds-05-rle-decode", "data-structures", "medium", "Run-length decode",
     "Argument: a run-length encoded string: a character followed by a "
     "positive decimal count (possibly multi-digit), repeated. Print the "
     "decoded string.",
     r'''let text = args[0]
let cs = text.chars()
let mut out = ""
let mut i = 0
while i < cs.len() {
    let ch = cs[i]
    i += 1
    let mut n = 0
    while i < cs.len() && cs[i] >= "0" && cs[i] <= "9" {
        n = n * 10 + int(cs[i])
        i += 1
    }
    for _ in 0..n { out += ch }
}
print(out)
''',
     [dict(name="basic", args=["a3b2c1"], inputs={}),
      dict(name="multi-digit", args=["x12y2"], inputs={}),
      dict(name="single", args=["q5"], inputs={})],
     _rle_dec_expect)

def _word_hist_expect(args, inputs):
    from collections import Counter
    c = Counter(args)
    return (out_lines(f"{k}: {c[k]}" for k in sorted(c)), None)

task("ds-06-word-histogram", "data-structures", "easy", "Word histogram",
     "Arguments are words. For each distinct word, print one line "
     "`word: count`, sorted lexicographically by word. No arguments "
     "prints nothing.",
     SORTED_KEYS + r'''
let mut m: map<string, int> = {}
for w in args {
    if w in m { m[w] = m[w] + 1 } else { m[w] = 1 }
}
for k in sorted_keys(m) { print("${k}: ${m[k]}") }
''',
     [dict(name="basic", args=["b", "a", "b", "c", "a", "b"], inputs={}),
      dict(name="single", args=["only"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _word_hist_expect,
     python=r'''import sys
from collections import Counter
c = Counter(sys.argv[1:])
for k in sorted(c):
    print(f"{k}: {c[k]}")
''')

def _char_hist_expect(args, inputs):
    from collections import Counter
    c = Counter(args[0]) if args else Counter()
    return (out_lines(f"{k}: {c[k]}" for k in sorted(c)), None)

task("ds-07-char-histogram", "data-structures", "easy", "Character histogram",
     "Argument: a single string (first argument). For each distinct "
     "character, print one line `c: count`, sorted by character. An "
     "empty-string argument prints nothing. (Inputs contain no spaces.)",
     SORTED_KEYS + r'''
let mut m: map<string, int> = {}
for c in args[0].chars() {
    if c in m { m[c] = m[c] + 1 } else { m[c] = 1 }
}
for k in sorted_keys(m) { print("${k}: ${m[k]}") }
''',
     [dict(name="basic", args=["banana"], inputs={}),
      dict(name="digits", args=["a1a2"], inputs={}),
      dict(name="one-char", args=["zzzz"], inputs={})],
     _char_hist_expect)

def _merge_expect(args, inputs):
    ivs = []
    for ln in lines_of(inputs["input.txt"]):
        if ln.strip():
            a, b2 = ln.split()
            ivs.append((int(a), int(b2)))
    ivs.sort()
    merged = []
    for s, e in ivs:
        if merged and s <= merged[-1][1]:
            if e > merged[-1][1]:
                merged[-1] = (merged[-1][0], e)
        else:
            merged.append((s, e))
    return (out_lines(f"{s} {e}" for s, e in merged), None)

task("ds-08-merge-intervals", "data-structures", "hard", "Merge intervals",
     "Read `input.txt`: each line is `start end` (integers, start <= end). "
     "Print the merged intervals, sorted by start, one per line as "
     "`start end`. Intervals merge when they overlap or touch "
     "(next.start <= current.end).",
     LINES_FN + r'''
let mut starts: list<int> = []
let mut ends: list<int> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    starts.push(int(parts[0]))
    ends.push(int(parts[1]))
}
for i in 0..starts.len() {
    for j in i + 1..starts.len() {
        if starts[j] < starts[i] {
            let ts = starts[i]
            starts[i] = starts[j]
            starts[j] = ts
            let te = ends[i]
            ends[i] = ends[j]
            ends[j] = te
        }
    }
}
let mut ci = 0
while ci < starts.len() {
    let mut s = starts[ci]
    let mut e = ends[ci]
    let mut j = ci + 1
    while j < starts.len() && starts[j] <= e {
        if ends[j] > e { e = ends[j] }
        j += 1
    }
    print("${s} ${e}")
    ci = j
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "1 3\n2 6\n8 10\n15 18\n"}),
      dict(name="unsorted", args=[], inputs={"input.txt": "8 10\n1 3\n2 6\n"}),
      dict(name="touching", args=[], inputs={"input.txt": "1 4\n4 7\n9 10\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _merge_expect, interface="file",
     python=r'''ivs = []
for ln in open('input.txt').read().splitlines():
    if ln.strip():
        a, b = ln.split()
        ivs.append((int(a), int(b)))
ivs.sort()
merged = []
for s, e in ivs:
    if merged and s <= merged[-1][1]:
        merged[-1] = (merged[-1][0], max(merged[-1][1], e))
    else:
        merged.append((s, e))
for s, e in merged:
    print(s, e)
''')

def _two_sum_expect(args, inputs):
    target = int(args[0])
    xs = [int(a) for a in args[1:]]
    for i in range(len(xs)):
        for j in range(i + 1, len(xs)):
            if xs[i] + xs[j] == target:
                return (f"{i} {j}\n", None)
    return ("none\n", None)

task("ds-09-two-sum", "data-structures", "medium", "Two-sum indices",
     "Arguments: a target integer, then a list of integers. Print "
     "`i j` (0-based indices into the list, i < j) for the first pair "
     "whose values sum to the target, scanning by smallest i then "
     "smallest j. If no pair exists print `none`.",
     r'''let target = int(args[0])
let nums = [int(a) for a in args.slice(1, args.len())]
let mut found = false
for i in 0..nums.len() {
    for j in i + 1..nums.len() {
        if nums[i] + nums[j] == target && found == false {
            print("${i} ${j}")
            found = true
        }
    }
}
if found == false { print("none") }
''',
     [dict(name="basic", args=["9", "2", "7", "11", "15"], inputs={}),
      dict(name="later-pair", args=["10", "1", "2", "3", "4"], inputs={}),
      dict(name="none-pair", args=["100", "1", "2", "3"], inputs={})],
     _two_sum_expect)

def _binsearch_expect(args, inputs):
    target = int(args[0])
    xs = [int(a) for a in args[1:]]
    idx = -1
    for i, x in enumerate(xs):
        if x == target:
            idx = i
    return (str(idx) + "\n", None)

task("ds-10-binary-search", "data-structures", "medium", "Binary search",
     "Arguments: a target integer, then a sorted (ascending, distinct) "
     "list of integers. Print the 0-based index of the target, or `-1` "
     "if absent.",
     r'''let target = int(args[0])
let nums = [int(a) for a in args.slice(1, args.len())]
let mut lo = 0
let mut hi = nums.len() - 1
let mut result = -1
while lo <= hi {
    let mid = (lo + hi) / 2
    if nums[mid] == target {
        result = mid
        hi = mid - 1
    } else if nums[mid] < target {
        lo = mid + 1
    } else {
        hi = mid - 1
    }
}
print(result)
''',
     [dict(name="hit", args=["7", "1", "3", "5", "7", "9"], inputs={}),
      dict(name="miss", args=["4", "1", "3", "5", "7"], inputs={}),
      dict(name="first-elem", args=["1", "1", "2", "3"], inputs={})],
     _binsearch_expect)

def _rotate_expect(args, inputs):
    k = int(args[0])
    xs = [int(a) for a in args[1:]]
    if not xs:
        return ("", None)
    k %= len(xs)
    ys = xs[k:] + xs[:k]
    return (" ".join(str(x) for x in ys) + "\n", None)

task("ds-11-rotate-left", "data-structures", "medium", "Rotate list left",
     "Arguments: an integer k, then a list of integers. Print the list "
     "rotated left by k mod len positions (negative k wraps), joined by "
     "single spaces. An empty list prints nothing.",
     JOIN + r'''
let nums = [int(a) for a in args.slice(1, args.len())]
if nums.len() > 0 {
    let mut k = int(args[0]) % nums.len()
    if k < 0 { k += nums.len() }
    let mut out: list<int> = []
    for i in 0..nums.len() { out.push(nums[(k + i) % nums.len()]) }
    print(join_space(out))
}
''',
     [dict(name="basic", args=["2", "1", "2", "3", "4", "5"], inputs={}),
      dict(name="wrap", args=["7", "1", "2", "3"], inputs={}),
      dict(name="negative", args=["-1", "1", "2", "3"], inputs={}),
      dict(name="empty-list", args=["3"], inputs={})],
     _rotate_expect)

def _queue_expect(args, inputs):
    q = []
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ENQ":
            q.append(int(p[1]))
        elif p[0] == "DEQ":
            out.append(str(q.pop(0)) if q else "empty")
        elif p[0] == "FRONT":
            out.append(str(q[0]) if q else "empty")
        elif p[0] == "SIZE":
            out.append(str(len(q)))
    return (out_lines(out), None)

task("ds-12-queue-sim", "data-structures", "medium", "Queue simulation",
     "Read `input.txt` commands, one per line: `ENQ x` (enqueue integer "
     "x, no output), `DEQ` (print the dequeued value or `empty`), "
     "`FRONT` (print the front value or `empty`), `SIZE` (print the "
     "queue size).",
     LINES_FN + r'''
let mut q: list<int> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ENQ" {
        q.push(int(parts[1]))
    } else if parts[0] == "DEQ" {
        if q.len() == 0 {
            print("empty")
        } else {
            print(q[0])
            q = q.slice(1, q.len())
        }
    } else if parts[0] == "FRONT" {
        if q.len() == 0 { print("empty") } else { print(q[0]) }
    } else if parts[0] == "SIZE" {
        print(q.len())
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "ENQ 1\nENQ 2\nFRONT\nDEQ\nSIZE\nDEQ\nDEQ\n"}),
      dict(name="empty-ops", args=[], inputs={"input.txt": "DEQ\nFRONT\nSIZE\n"}),
      dict(name="enqueue-only", args=[], inputs={"input.txt": "ENQ 9\nENQ 8\n"})],
     _queue_expect, interface="file",
     python=r'''q = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ENQ": q.append(int(p[1]))
    elif p[0] == "DEQ": print(q.pop(0) if q else "empty")
    elif p[0] == "FRONT": print(q[0] if q else "empty")
    elif p[0] == "SIZE": print(len(q))
''')

def _stack_expect(args, inputs):
    st = []
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "PUSH":
            st.append(int(p[1]))
        elif p[0] == "POP":
            out.append(str(st.pop()) if st else "empty")
        elif p[0] == "PEEK":
            out.append(str(st[-1]) if st else "empty")
        elif p[0] == "SIZE":
            out.append(str(len(st)))
    return (out_lines(out), None)

task("ds-13-stack-sim", "data-structures", "easy", "Stack simulation",
     "Read `input.txt` commands, one per line: `PUSH x` (push integer x, "
     "no output), `POP` (print the popped value or `empty`), `PEEK` "
     "(print the top value or `empty`), `SIZE` (print the stack size).",
     LINES_FN + r'''
let mut st: list<int> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "PUSH" {
        st.push(int(parts[1]))
    } else if parts[0] == "POP" {
        if st.len() == 0 { print("empty") } else { print(st.pop()) }
    } else if parts[0] == "PEEK" {
        if st.len() == 0 { print("empty") } else { print(st[st.len() - 1]) }
    } else if parts[0] == "SIZE" {
        print(st.len())
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "PUSH 1\nPUSH 2\nPEEK\nPOP\nSIZE\nPOP\nPOP\n"}),
      dict(name="empty-ops", args=[], inputs={"input.txt": "POP\nPEEK\nSIZE\n"}),
      dict(name="push-only", args=[], inputs={"input.txt": "PUSH 7\n"})],
     _stack_expect, interface="file",
     python=r'''st = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "PUSH": st.append(int(p[1]))
    elif p[0] == "POP": print(st.pop() if st else "empty")
    elif p[0] == "PEEK": print(st[-1] if st else "empty")
    elif p[0] == "SIZE": print(len(st))
''')

def _cum_expect(args, inputs):
    tot = 0
    out = []
    for a in args:
        tot += int(a)
        out.append(str(tot))
    return ((" ".join(out) + "\n") if out else "", None)

task("ds-14-cumulative-sum", "data-structures", "easy", "Cumulative sums",
     "Arguments are integers. Print the running totals, joined by single "
     "spaces on one line (e.g. args `1 2 3` -> `1 3 6`). No arguments "
     "prints nothing.",
     JOIN + r'''
let mut out: list<int> = []
let mut total = 0
for a in args {
    total += int(a)
    out.push(total)
}
if out.len() > 0 { print(join_space(out)) }
''',
     [dict(name="basic", args=["1", "2", "3", "4"], inputs={}),
      dict(name="negatives", args=["5", "-2", "10"], inputs={}),
      dict(name="empty", args=[], inputs={})],
     _cum_expect)

task("ds-15-palindrome", "data-structures", "easy", "Palindrome check",
     "Argument: a single string (first argument). Print `true` if it "
     "reads the same forwards and backwards (exact, case-sensitive), "
     "otherwise `false`. The empty string is a palindrome.",
     r'''let text = args[0]
let cs = text.chars()
let mut ok = true
for i in 0..cs.len() {
    if cs[i] != cs[cs.len() - 1 - i] { ok = false }
}
print(ok)
''',
     [dict(name="palindrome", args=["racecar"], inputs={}),
      dict(name="not-palindrome", args=["hello"], inputs={}),
      dict(name="even-length", args=["abba"], inputs={}),
      dict(name="case-matters", args=["Racecar"], inputs={})],
     lambda a, i: (b(a[0] == a[0][::-1]) + "\n", None),
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let s = &args[0];
    println!("{}", s.chars().eq(s.chars().rev()));
}
''')

def _anagram_expect(args, inputs):
    from collections import Counter
    return (b(Counter(args[0]) == Counter(args[1])) + "\n", None)

task("ds-16-anagram", "data-structures", "easy", "Anagram check",
     "Arguments: two strings. Print `true` if the second is an anagram "
     "of the first (same characters with the same multiplicities, "
     "case-sensitive), otherwise `false`.",
     SORTED_KEYS + r'''
if args[0].len() != args[1].len() {
    print(false)
} else {
    let mut a: map<string, int> = {}
    let mut bmap: map<string, int> = {}
    for c in args[0].chars() {
        if c in a { a[c] = a[c] + 1 } else { a[c] = 1 }
    }
    for c in args[1].chars() {
        if c in bmap { bmap[c] = bmap[c] + 1 } else { bmap[c] = 1 }
    }
    let mut ok = true
    for k in a.keys() {
        if (k in bmap) == false || bmap[k] != a[k] { ok = false }
    }
    print(ok)
}
''',
     [dict(name="anagram", args=["listen", "silent"], inputs={}),
      dict(name="not-anagram", args=["hello", "world"], inputs={}),
      dict(name="diff-length", args=["ab", "aab"], inputs={})],
     _anagram_expect)

def _caesar(s, shift):
    out = []
    for ch in s:
        if "a" <= ch <= "z":
            out.append(chr((ord(ch) - 97 + shift) % 26 + 97))
        elif "A" <= ch <= "Z":
            out.append(chr((ord(ch) - 65 + shift) % 26 + 65))
        else:
            out.append(ch)
    return "".join(out)

_CAESAR_VANTA = r'''
import "raw"
fn shift_text(text: string, shift: int) -> string {
    let lower = "abcdefghijklmnopqrstuvwxyz"
    let upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
    let bytes = raw.from_string(text)
    let mut out = ""
    for i in 0..bytes.len() {
        let code = bytes[i]
        if code >= 97 && code <= 122 {
            let idx = (code - 97 + shift) % 26
            let fixed = if idx < 0 { idx + 26 } else { idx }
            out += lower[fixed]
        } else if code >= 65 && code <= 90 {
            let idx = (code - 65 + shift) % 26
            let fixed = if idx < 0 { idx + 26 } else { idx }
            out += upper[fixed]
        } else {
            out += text.chars()[i]
        }
    }
    return out
}
fn joined_args() -> string {
    let mut t = ""
    for i in 1..args.len() {
        if i > 1 { t += " " }
        t += args[i]
    }
    return t
}
'''

task("ds-17-caesar-encode", "data-structures", "medium", "Caesar cipher encode",
     "Arguments: an integer shift, then text words. Join the words after "
     "the shift with single spaces, shift every ASCII letter by `shift` "
     "positions within its case (wrapping, negative shifts wrap too), "
     "leave other characters unchanged, and print the result.",
     _CAESAR_VANTA + r'''
print(shift_text(joined_args(), int(args[0])))
''',
     [dict(name="basic", args=["3", "hello", "world"], inputs={}),
      dict(name="wrap", args=["5", "xyz"], inputs={}),
      dict(name="negative", args=["-1", "bcd"], inputs={}),
      dict(name="mixed", args=["1", "AbC", "zZ!"], inputs={})],
     lambda a, i: (_caesar(" ".join(a[1:]), int(a[0])) + "\n", None),
     python=r'''import sys
shift = int(sys.argv[1])
text = " ".join(sys.argv[2:])
out = []
for ch in text:
    if "a" <= ch <= "z": out.append(chr((ord(ch) - 97 + shift) % 26 + 97))
    elif "A" <= ch <= "Z": out.append(chr((ord(ch) - 65 + shift) % 26 + 65))
    else: out.append(ch)
print("".join(out))
''',
     rust=r'''use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let shift: i32 = args[0].parse().unwrap();
    let text = args[1..].join(" ");
    let mut out = String::new();
    for ch in text.chars() {
        if ch.is_ascii_lowercase() {
            let v = (ch as i32 - 97 + shift).rem_euclid(26);
            out.push((97 + v) as u8 as char);
        } else if ch.is_ascii_uppercase() {
            let v = (ch as i32 - 65 + shift).rem_euclid(26);
            out.push((65 + v) as u8 as char);
        } else { out.push(ch); }
    }
    println!("{}", out);
}
''')

task("ds-18-caesar-decode", "data-structures", "medium", "Caesar cipher decode",
     "Arguments: an integer shift, then text words (the encoding shift). "
     "Join the words after the shift with single spaces, shift every "
     "ASCII letter BACK by `shift` positions within its case (wrapping), "
     "leave other characters unchanged, and print the result.",
     _CAESAR_VANTA + r'''
print(shift_text(joined_args(), -int(args[0])))
''',
     [dict(name="basic", args=["3", "khoor", "zruog"], inputs={}),
      dict(name="wrap", args=["5", "cde"], inputs={}),
      dict(name="mixed", args=["1", "BcD"], inputs={})],
     lambda a, i: (_caesar(" ".join(a[1:]), -int(a[0])) + "\n", None))

def _transpose_expect(args, inputs):
    rows = [[int(x) for x in ln.split()] for ln in lines_of(inputs["input.txt"]) if ln.strip()]
    if not rows:
        return ("", None)
    cols = [[rows[r][c] for r in range(len(rows))] for c in range(len(rows[0]))]
    return (out_lines(" ".join(str(x) for x in row) for row in cols), None)

task("ds-19-transpose", "data-structures", "medium", "Transpose a matrix",
     "Read `input.txt`: rows of space-separated integers forming a "
     "rectangular matrix. Print the transposed matrix: each row on its "
     "own line, values joined by single spaces.",
     LINES_FN + JOIN + r'''
let mut rows: list<list<int>> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let mut row: list<int> = []
    for tok in line.split(" ") {
        if tok != "" { row.push(int(tok)) }
    }
    rows.push(row)
}
if rows.len() > 0 {
    for c in 0..rows[0].len() {
        let mut outrow: list<int> = []
        for r in 0..rows.len() { outrow.push(rows[r][c]) }
        print(join_space(outrow))
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "1 2 3\n4 5 6\n"}),
      dict(name="square", args=[], inputs={"input.txt": "1 2\n3 4\n"}),
      dict(name="single-row", args=[], inputs={"input.txt": "7 8 9\n"})],
     _transpose_expect, interface="file",
     python=r'''rows = [[int(x) for x in ln.split()] for ln in open('input.txt').read().splitlines() if ln.strip()]
for c in range(len(rows[0])):
    print(" ".join(str(rows[r][c]) for r in range(len(rows))))
''')

def _dot_expect(args, inputs):
    n = int(args[0])
    a = [int(x) for x in args[1:1 + n]]
    b2 = [int(x) for x in args[1 + n:1 + 2 * n]]
    return (str(sum(x * y for x, y in zip(a, b2))) + "\n", None)

task("ds-20-dot-product", "data-structures", "easy", "Dot product of integer vectors",
     "Arguments: a count n, then n integers (vector a), then n integers "
     "(vector b). Print the dot product sum(a[i] * b[i]).",
     r'''let n = int(args[0])
let mut total = 0
for i in 0..n {
    total += int(args[1 + i]) * int(args[1 + n + i])
}
print(total)
''',
     [dict(name="basic", args=["3", "1", "2", "3", "4", "5", "6"], inputs={}),
      dict(name="with-negatives", args=["2", "-1", "3", "4", "-5"], inputs={}),
      dict(name="zero-length", args=["0"], inputs={})],
     _dot_expect)

# ============================================================ services

def _kv_expect(args, inputs):
    m = {}
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "SET":
            m[p[1]] = p[2]
        elif p[0] == "GET":
            out.append(m.get(p[1], "NULL"))
        elif p[0] == "DEL":
            out.append("OK" if m.pop(p[1], None) is not None else "NULL")
        elif p[0] == "KEYS":
            out.append(" ".join(sorted(m)))
    return (out_lines(out), None)

task("svc-01-kv-store", "small-services", "medium", "Key-value store commands",
     "Read `input.txt` commands: `SET k v` (store, no output), `GET k` "
     "(print the value, or `NULL` if absent), `DEL k` (print `OK` if the "
     "key existed and was removed, else `NULL`), `KEYS` (print all keys "
     "sorted lexicographically, space-joined, on one line; empty line if "
     "none). Keys and values are single tokens.",
     LINES_FN + SORTED_KEYS + r'''
let mut m: map<string, string> = {}
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "SET" {
        m[parts[1]] = parts[2]
    } else if parts[0] == "GET" {
        if parts[1] in m { print(m[parts[1]]) } else { print("NULL") }
    } else if parts[0] == "DEL" {
        if parts[1] in m {
            print("OK")
            m.delete(parts[1])
        } else {
            print("NULL")
        }
    } else if parts[0] == "KEYS" {
        let mut s = ""
        let ks = sorted_keys(m)
        for i in 0..ks.len() {
            if i > 0 { s += " " }
            s += ks[i]
        }
        print(s)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "SET a 1\nSET b 2\nGET a\nGET c\nKEYS\nDEL a\nGET a\nKEYS\n"}),
      dict(name="overwrite", args=[], inputs={"input.txt": "SET x 1\nSET x 9\nGET x\n"}),
      dict(name="del-missing", args=[], inputs={"input.txt": "DEL nope\nKEYS\n"})],
     _kv_expect, interface="file",
     python=r'''m = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "SET": m[p[1]] = p[2]
    elif p[0] == "GET": print(m.get(p[1], "NULL"))
    elif p[0] == "DEL": print("OK" if m.pop(p[1], None) is not None else "NULL")
    elif p[0] == "KEYS": print(" ".join(sorted(m)))
''')

def _todo_expect(args, inputs):
    items = []
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ADD":
            items.append(" ".join(p[1:]))
        elif p[0] == "LIST":
            out.extend(f"{n + 1}. {t}" for n, t in enumerate(items))
        elif p[0] == "DONE":
            n = int(p[1])
            if 1 <= n <= len(items):
                items.pop(n - 1)
        elif p[0] == "COUNT":
            out.append(str(len(items)))
    return (out_lines(out), None)

task("svc-02-todo-list", "small-services", "medium", "Todo list commands",
     "Read `input.txt` commands: `ADD <text>` (append the rest of the "
     "line as a task, no output), `LIST` (print each task as "
     "`N. text`, 1-based), `DONE n` (remove task n, 1-based; invalid n "
     "ignored, no output), `COUNT` (print the number of tasks).",
     LINES_FN + r'''
let mut items: list<string> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ADD" {
        let mut text = ""
        for i in 1..parts.len() {
            if i > 1 { text += " " }
            text += parts[i]
        }
        items.push(text)
    } else if parts[0] == "LIST" {
        for i in 0..items.len() { print("${i + 1}. ${items[i]}") }
    } else if parts[0] == "DONE" {
        let n = int(parts[1])
        if n >= 1 && n <= items.len() {
            let mut kept: list<string> = []
            for i in 0..items.len() {
                if i != n - 1 { kept.push(items[i]) }
            }
            items = kept
        }
    } else if parts[0] == "COUNT" {
        print(items.len())
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "ADD buy milk\nADD code\nLIST\nCOUNT\nDONE 1\nLIST\n"}),
      dict(name="empty-list", args=[], inputs={"input.txt": "LIST\nCOUNT\n"}),
      dict(name="bad-done", args=[], inputs={"input.txt": "ADD x\nDONE 5\nLIST\n"})],
     _todo_expect, interface="file",
     python=r'''items = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ADD": items.append(" ".join(p[1:]))
    elif p[0] == "LIST":
        for n, t in enumerate(items, 1): print(f"{n}. {t}")
    elif p[0] == "DONE":
        n = int(p[1])
        if 1 <= n <= len(items): items.pop(n - 1)
    elif p[0] == "COUNT": print(len(items))
''')

def _log_expect(args, inputs):
    order = ["DEBUG", "INFO", "WARN", "ERROR"]
    thr = order.index(args[0])
    out = []
    for ln in lines_of(inputs["input.txt"]):
        lvl = ln.split(" ")[0]
        if lvl in order and order.index(lvl) >= thr:
            out.append(ln)
    return (out_lines(out), None)

task("svc-03-log-filter", "small-services", "easy", "Filter log lines by level",
     "Argument: a minimum level, one of DEBUG, INFO, WARN, ERROR "
     "(in that severity order). Read `input.txt` log lines of the form "
     "`LEVEL message...` and print each line whose level is at or above "
     "the minimum.",
     LINES_FN + r'''
fn level_rank(lvl: string) -> int {
    if lvl == "DEBUG" { return 0 }
    if lvl == "INFO" { return 1 }
    if lvl == "WARN" { return 2 }
    return 3
}
let thr = level_rank(args[0])
for line in input_lines() {
    if line == "" { continue }
    let lvl = line.split(" ")[0]
    if level_rank(lvl) >= thr { print(line) }
}
''',
     [dict(name="warn-up", args=["WARN"], inputs={"input.txt": "DEBUG boot\nINFO start\nWARN slow\nERROR boom\nINFO ok\n"}),
      dict(name="error-only", args=["ERROR"], inputs={"input.txt": "INFO fine\nERROR bad\n"}),
      dict(name="debug-all", args=["DEBUG"], inputs={"input.txt": "DEBUG a\nINFO b\n"})],
     _log_expect, interface="file")

def _route_expect(args, inputs):
    routes = []
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ROUTE":
            routes.append((p[1], p[2]))
        elif p[0] == "REQ":
            method, path = p[1], p[2]
            hit = "404"
            psegs = path.split("/")
            for rm, pat in routes:
                if rm != method:
                    continue
                rsegs = pat.split("/")
                if len(rsegs) != len(psegs):
                    continue
                ok = True
                for a, bseg in zip(rsegs, psegs):
                    if a.startswith("<") and a.endswith(">"):
                        if bseg == "":
                            ok = False
                    elif a != bseg:
                        ok = False
                if ok:
                    hit = pat
                    break
            out.append(hit)
    return (out_lines(out), None)

task("svc-04-router", "small-services", "hard", "URL router matching",
     "Read `input.txt` commands: `ROUTE METHOD pattern` registers a "
     "route; `REQ METHOD path` prints the first registered pattern that "
     "matches (same method, same number of `/`-separated segments, "
     "literal segments equal, `<name>` segments match any single "
     "non-empty segment), or `404` if none matches.",
     LINES_FN + r'''
let mut methods: list<string> = []
let mut patterns: list<string> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ROUTE" {
        methods.push(parts[1])
        patterns.push(parts[2])
    } else if parts[0] == "REQ" {
        let psegs = parts[2].split("/")
        let mut hit = "404"
        for r in 0..patterns.len() {
            if methods[r] != parts[1] { continue }
            let rsegs = patterns[r].split("/")
            if rsegs.len() != psegs.len() { continue }
            let mut ok = true
            for i in 0..rsegs.len() {
                let seg = rsegs[i]
                if seg.starts_with("<") && seg.ends_with(">") {
                    if psegs[i] == "" { ok = false }
                } else if seg != psegs[i] {
                    ok = false
                }
            }
            if ok && hit == "404" { hit = patterns[r] }
        }
        print(hit)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "ROUTE GET /users/<id>\nROUTE GET /users/new\nROUTE POST /users/<id>\nREQ GET /users/42\nREQ GET /users/new\nREQ DELETE /users/42\nREQ GET /nope\n"}),
      dict(name="no-routes", args=[], inputs={"input.txt": "REQ GET /x\n"}),
      dict(name="segment-count", args=[], inputs={"input.txt": "ROUTE GET /a/<x>/c\nREQ GET /a/b\nREQ GET /a/b/c\n"})],
     _route_expect, interface="file")

def _rate_expect(args, inputs):
    cap, refill = int(args[0]), int(args[1])
    tokens = cap
    last = None
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        t = int(ln.strip())
        if last is None:
            last = t
        else:
            add = (t - last) // refill
            tokens = min(cap, tokens + add)
            last += add * refill
        if tokens > 0:
            tokens -= 1
            out.append("ALLOW")
        else:
            out.append("DENY")
    return (out_lines(out), None)

task("svc-05-rate-limiter", "small-services", "hard", "Token-bucket rate limiter",
     "Arguments: capacity cap, refill period R seconds (both positive "
     "ints). Read `input.txt`: one integer timestamp per line, "
     "non-decreasing. Simulate a token bucket starting full: before each "
     "request, add floor((t - last)/R) tokens (capped at cap) and "
     "advance last by that many periods. Print `ALLOW` and spend a token "
     "if one is available, else `DENY`.",
     LINES_FN + r'''
let cap = int(args[0])
let refill = int(args[1])
let mut tokens = cap
let mut last = 0
let mut started = false
for line in input_lines() {
    if line.trim() == "" { continue }
    let t = int(line.trim())
    if started == false {
        last = t
        started = true
    } else {
        let add = (t - last) / refill
        tokens += add
        if tokens > cap { tokens = cap }
        last += add * refill
    }
    if tokens > 0 {
        tokens -= 1
        print("ALLOW")
    } else {
        print("DENY")
    }
}
''',
     [dict(name="basic", args=["2", "10"], inputs={"input.txt": "0\n1\n2\n10\n11\n25\n"}),
      dict(name="burst", args=["3", "5"], inputs={"input.txt": "0\n0\n0\n0\n5\n"}),
      dict(name="single", args=["1", "10"], inputs={"input.txt": "100\n"})],
     _rate_expect, interface="file")

def _config_expect(args, inputs):
    m = {}
    for ln in lines_of(inputs["input.txt"]):
        s = ln.strip()
        if not s or s.startswith("#"):
            continue
        k, _, v = s.partition("=")
        m[k.strip()] = v.strip()
    return (out_lines(f"{k}={m[k]}" for k in sorted(m)), None)

task("svc-06-config-parser", "small-services", "medium", "Parse config file",
     "Read `input.txt` config lines `key = value` (spaces around `=` "
     "optional). Ignore blank lines and lines whose first non-space "
     "character is `#`. If a key repeats, the last value wins. Print "
     "`key=value` lines sorted by key.",
     LINES_FN + SORTED_KEYS + r'''
let mut m: map<string, string> = {}
for line in input_lines() {
    let s = line.trim()
    if s == "" || s.starts_with("#") { continue }
    let parts = s.split("=")
    let key = parts[0].trim()
    let mut val = ""
    if parts.len() > 1 { val = parts[1].trim() }
    m[key] = val
}
for k in sorted_keys(m) { print("${k}=${m[k]}") }
''',
     [dict(name="basic", args=[], inputs={"input.txt": "# comment\nport = 8080\nhost=localhost\nport = 9090\n\ndebug = true\n"}),
      dict(name="only-comments", args=[], inputs={"input.txt": "# one\n# two\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _config_expect, interface="file",
     python=r'''m = {}
for ln in open('input.txt').read().splitlines():
    s = ln.strip()
    if not s or s.startswith('#'): continue
    k, _, v = s.partition('=')
    m[k.strip()] = v.strip()
for k in sorted(m):
    print(f"{k}={m[k]}")
''')

def _template_expect(args, inputs):
    rendered = inputs["input.txt"]
    for a in args:
        k, _, v = a.partition("=")
        rendered = rendered.replace("{{" + k + "}}", v)
    return (rendered + "\n", None)

task("svc-07-template-render", "small-services", "medium", "Template rendering",
     "Read the whole of `input.txt` as a template. Arguments are "
     "`key=value` pairs. Replace every occurrence of `{{key}}` with the "
     "value (placeholders without a matching argument stay unchanged; "
     "keys inside braces contain no spaces). Print the rendered template "
     "followed by a newline. (Test templates have no trailing newline.)",
     r'''
import "io"
let mut rendered = io.read_file("input.txt")
for a in args {
    let parts = a.split("=")
    let key = parts[0]
    let mut val = ""
    if parts.len() > 1 { val = parts[1] }
    rendered = rendered.replace("{{" + key + "}}", val)
}
print(rendered)
''',
     [dict(name="basic", args=["name=Ada", "item=book"], inputs={"input.txt": "Hello {{name}}, you bought a {{item}}. Bye {{name}}."}),
      dict(name="unknown-kept", args=["x=1"], inputs={"input.txt": "Value {{y}} and {{x}}"}),
      dict(name="no-args-match", args=[], inputs={"input.txt": "static text"})],
     _template_expect, interface="file+args",
     python=r'''import sys
r = open('input.txt').read()
for a in sys.argv[1:]:
    k, _, v = a.partition('=')
    r = r.replace('{{' + k + '}}', v)
print(r)
''')

def _inventory_expect(args, inputs):
    m = {}
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ADD":
            m[p[1]] = m.get(p[1], 0) + int(p[2])
        elif p[0] == "SELL":
            have = m.get(p[1], 0)
            if have >= int(p[2]):
                m[p[1]] = have - int(p[2])
                out.append("OK")
            else:
                out.append("INSUFFICIENT")
        elif p[0] == "STOCK":
            out.append(str(m.get(p[1], 0)))
    return (out_lines(out), None)

task("svc-08-inventory", "small-services", "medium", "Inventory service",
     "Read `input.txt` commands: `ADD item qty`, `SELL item qty` (print "
     "`OK` and decrement if enough stock, else print `INSUFFICIENT` and "
     "change nothing), `STOCK item` (print current quantity, 0 if item "
     "unknown). Items are single tokens, quantities positive ints.",
     LINES_FN + r'''
let mut m: map<string, int> = {}
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ADD" {
        if parts[1] in m { m[parts[1]] = m[parts[1]] + int(parts[2]) } else { m[parts[1]] = int(parts[2]) }
    } else if parts[0] == "SELL" {
        let have = if parts[1] in m { m[parts[1]] } else { 0 }
        if have >= int(parts[2]) {
            m[parts[1]] = have - int(parts[2])
            print("OK")
        } else {
            print("INSUFFICIENT")
        }
    } else if parts[0] == "STOCK" {
        if parts[1] in m { print(m[parts[1]]) } else { print(0) }
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "ADD apples 10\nSELL apples 4\nSTOCK apples\nSELL apples 9\nSTOCK apples\nSTOCK pears\n"}),
      dict(name="sell-unknown", args=[], inputs={"input.txt": "SELL ghost 1\n"}),
      dict(name="add-accumulates", args=[], inputs={"input.txt": "ADD x 2\nADD x 3\nSTOCK x\n"})],
     _inventory_expect, interface="file",
     python=r'''m = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ADD": m[p[1]] = m.get(p[1], 0) + int(p[2])
    elif p[0] == "SELL":
        if m.get(p[1], 0) >= int(p[2]):
            m[p[1]] -= int(p[2]); print("OK")
        else: print("INSUFFICIENT")
    elif p[0] == "STOCK": print(m.get(p[1], 0))
''')

def _counter_expect(args, inputs):
    v = 0
    out = []
    for ln in lines_of(inputs["input.txt"]):
        c = ln.strip()
        if c == "INC": v += 1
        elif c == "DEC": v -= 1
        elif c == "GET": out.append(str(v))
        elif c == "RESET": v = 0
    return (out_lines(out), None)

task("svc-09-counter", "small-services", "easy", "Counter service",
     "Read `input.txt` commands (one per line): `INC`, `DEC`, `GET` "
     "(print current value), `RESET` (set to 0). The counter starts at "
     "0 and may go negative.",
     LINES_FN + r'''
let mut v = 0
for line in input_lines() {
    let c = line.trim()
    if c == "INC" { v += 1 }
    else if c == "DEC" { v -= 1 }
    else if c == "GET" { print(v) }
    else if c == "RESET" { v = 0 }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "INC\nINC\nGET\nDEC\nGET\nRESET\nGET\n"}),
      dict(name="negative", args=[], inputs={"input.txt": "DEC\nDEC\nGET\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _counter_expect, interface="file",
     rust=r'''use std::fs;
fn main() {
    let text = fs::read_to_string("input.txt").unwrap();
    let mut v: i64 = 0;
    for ln in text.lines() {
        match ln.trim() {
            "INC" => v += 1,
            "DEC" => v -= 1,
            "GET" => println!("{}", v),
            "RESET" => v = 0,
            _ => {}
        }
    }
}
''')

def _url_params_expect(args, inputs):
    url = args[0].split("#", 1)[0]
    if "?" not in url:
        return ("", None)
    q = url.split("?", 1)[1]
    pairs = []
    for part in q.split("&"):
        if not part:
            continue
        k, _, v = part.partition("=")
        pairs.append((k, v))
    pairs.sort()
    return (out_lines(f"{k}={v}" for k, v in pairs), None)

task("svc-10-url-params", "small-services", "medium", "Parse URL query params",
     "Argument: one URL string. Strip any `#fragment`, take the query "
     "after `?` (if none, print nothing), split on `&`, and print each "
     "`key=value` param on its own line sorted by (key, value). A param "
     "without `=` has an empty value.",
     r'''let url = args[0].split("#")[0]
let parts = url.split("?")
if parts.len() > 1 {
    let mut pairs: list<string> = []
    for part in parts[1].split("&") {
        if part != "" { pairs.push(part) }
    }
    pairs = pairs.sorted()
    for p in pairs {
        let kv = p.split("=")
        if kv.len() > 1 {
            print("${kv[0]}=${kv[1]}")
        } else {
            print("${kv[0]}=")
        }
    }
}
''',
     [dict(name="basic", args=["https://x.io/p?b=2&a=1#frag"], inputs={}),
      dict(name="no-query", args=["https://x.io/path"], inputs={}),
      dict(name="bare-key", args=["http://h/?flag&x=3"], inputs={})],
     _url_params_expect)

def _bank_expect(args, inputs):
    bal = 0
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "DEPOSIT":
            bal += int(p[1])
        elif p[0] == "WITHDRAW":
            if int(p[1]) <= bal:
                bal -= int(p[1]); out.append("OK")
            else:
                out.append("INSUFFICIENT")
        elif p[0] == "BALANCE":
            out.append(str(bal))
    return (out_lines(out), None)

task("svc-11-bank-account", "small-services", "easy", "Bank account commands",
     "Read `input.txt`: `DEPOSIT n` (no output), `WITHDRAW n` (print "
     "`OK` and subtract if balance covers it, else print `INSUFFICIENT` "
     "and change nothing), `BALANCE` (print balance). Start at 0.",
     LINES_FN + r'''
let mut bal = 0
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "DEPOSIT" {
        bal += int(parts[1])
    } else if parts[0] == "WITHDRAW" {
        if int(parts[1]) <= bal {
            bal -= int(parts[1])
            print("OK")
        } else {
            print("INSUFFICIENT")
        }
    } else if parts[0] == "BALANCE" {
        print(bal)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "DEPOSIT 100\nBALANCE\nWITHDRAW 30\nBALANCE\nWITHDRAW 100\nBALANCE\n"}),
      dict(name="overdraw-empty", args=[], inputs={"input.txt": "WITHDRAW 5\nBALANCE\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _bank_expect, interface="file",
     python=r'''bal = 0
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "DEPOSIT": bal += int(p[1])
    elif p[0] == "WITHDRAW":
        if int(p[1]) <= bal: bal -= int(p[1]); print("OK")
        else: print("INSUFFICIENT")
    elif p[0] == "BALANCE": print(bal)
''')

def _rest(parts, start):
    return " ".join(parts[start:])

def _library_expect(args, inputs):
    borrowed = set()
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        title = _rest(p, 1)
        if p[0] == "BORROW":
            if title in borrowed: out.append("UNAVAILABLE")
            else: borrowed.add(title); out.append("OK")
        elif p[0] == "RETURN":
            if title in borrowed: borrowed.discard(title); out.append("OK")
            else: out.append("NOT_BORROWED")
        elif p[0] == "AVAILABLE":
            out.append(b(title not in borrowed))
    return (out_lines(out), None)

task("svc-12-library-loan", "small-services", "medium", "Library loan service",
     "Read `input.txt`: `BORROW <title>` (rest of line is the title; "
     "print `OK`, or `UNAVAILABLE` if already borrowed), `RETURN "
     "<title>` (print `OK`, or `NOT_BORROWED`), `AVAILABLE <title>` "
     "(print `true` if not currently borrowed, else `false`).",
     LINES_FN + r'''
let mut borrowed: list<string> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    let mut title = ""
    for i in 1..parts.len() {
        if i > 1 { title += " " }
        title += parts[i]
    }
    if parts[0] == "BORROW" {
        if borrowed.contains(title) {
            print("UNAVAILABLE")
        } else {
            borrowed.push(title)
            print("OK")
        }
    } else if parts[0] == "RETURN" {
        if borrowed.contains(title) {
            print("OK")
            let mut kept: list<string> = []
            for t in borrowed {
                if t != title { kept.push(t) }
            }
            borrowed = kept
        } else {
            print("NOT_BORROWED")
        }
    } else if parts[0] == "AVAILABLE" {
        print(borrowed.contains(title) == false)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "BORROW Dune\nAVAILABLE Dune\nBORROW Dune\nRETURN Dune\nAVAILABLE Dune\nRETURN Dune\n"}),
      dict(name="titles-with-spaces", args=[], inputs={"input.txt": "BORROW The Hobbit\nRETURN The Hobbit\nAVAILABLE The Hobbit\n"}),
      dict(name="return-never-borrowed", args=[], inputs={"input.txt": "RETURN Unknown\n"})],
     _library_expect, interface="file")

def _elevator_expect(args, inputs):
    floor = 1
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "FLOOR":
            n = int(p[1])
            if 1 <= n <= 10:
                floor = n; out.append(str(n))
            else:
                out.append("ERROR")
        elif p[0] == "STATE":
            out.append(str(floor))
    return (out_lines(out), None)

task("svc-13-elevator", "small-services", "easy", "Elevator controller",
     "Read `input.txt`: `FLOOR n` — if 1 <= n <= 10, move there and "
     "print n, else print `ERROR` and stay. `STATE` prints the current "
     "floor. Start at floor 1.",
     LINES_FN + r'''
let mut floor = 1
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "FLOOR" {
        let n = int(parts[1])
        if n >= 1 && n <= 10 {
            floor = n
            print(n)
        } else {
            print("ERROR")
        }
    } else if parts[0] == "STATE" {
        print(floor)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "STATE\nFLOOR 5\nSTATE\nFLOOR 99\nSTATE\nFLOOR 0\n"}),
      dict(name="bounds", args=[], inputs={"input.txt": "FLOOR 10\nFLOOR 1\nSTATE\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _elevator_expect, interface="file")

def _traffic_expect(args, inputs):
    colors = ["RED", "GREEN", "YELLOW"]
    cur = 0
    out = []
    for ln in lines_of(inputs["input.txt"]):
        c = ln.strip()
        if c == "NEXT":
            cur = (cur + 1) % 3
            out.append(colors[cur])
        elif c == "STATE":
            out.append(colors[cur])
    return (out_lines(out), None)

task("svc-14-traffic-light", "small-services", "easy", "Traffic light state machine",
     "A light cycles RED -> GREEN -> YELLOW -> RED, starting at RED. "
     "Read `input.txt`: `NEXT` advances and prints the new color; "
     "`STATE` prints the current color.",
     LINES_FN + r'''
let mut state = "RED"
for line in input_lines() {
    let c = line.trim()
    if c == "NEXT" {
        if state == "RED" { state = "GREEN" }
        else if state == "GREEN" { state = "YELLOW" }
        else { state = "RED" }
        print(state)
    } else if c == "STATE" {
        print(state)
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "STATE\nNEXT\nNEXT\nSTATE\nNEXT\nNEXT\n"}),
      dict(name="state-only", args=[], inputs={"input.txt": "STATE\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _traffic_expect, interface="file")

def _parking_expect(args, inputs):
    cap = int(args[0])
    parked = []
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ENTER":
            if p[1] in parked:
                out.append("OK")
            elif len(parked) >= cap:
                out.append("FULL")
            else:
                parked.append(p[1]); out.append("OK")
        elif p[0] == "EXIT":
            if p[1] in parked:
                parked.remove(p[1]); out.append("OK")
            else:
                out.append("NOT_FOUND")
        elif p[0] == "LIST":
            out.append(" ".join(sorted(parked)))
        elif p[0] == "COUNT":
            out.append(str(len(parked)))
    return (out_lines(out), None)

task("svc-15-parking-lot", "small-services", "medium", "Parking lot service",
     "Argument: capacity (positive int). Read `input.txt`: `ENTER plate` "
     "(print `OK`; `FULL` if at capacity; re-entering a parked plate "
     "prints `OK` and changes nothing), `EXIT plate` (print `OK` or "
     "`NOT_FOUND`), `LIST` (parked plates sorted, space-joined, one "
     "line), `COUNT` (print number parked).",
     LINES_FN + SORTED_KEYS + r'''
let cap = int(args[0])
let mut parked: list<string> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ENTER" {
        if parked.contains(parts[1]) {
            print("OK")
        } else if parked.len() >= cap {
            print("FULL")
        } else {
            parked.push(parts[1])
            print("OK")
        }
    } else if parts[0] == "EXIT" {
        if parked.contains(parts[1]) {
            print("OK")
            let mut kept: list<string> = []
            for p in parked {
                if p != parts[1] { kept.push(p) }
            }
            parked = kept
        } else {
            print("NOT_FOUND")
        }
    } else if parts[0] == "LIST" {
        let mut sorted_parked = copy(parked)
        sorted_parked = sorted_parked.sorted()
        let mut s = ""
        for i in 0..sorted_parked.len() {
            if i > 0 { s += " " }
            s += sorted_parked[i]
        }
        print(s)
    } else if parts[0] == "COUNT" {
        print(parked.len())
    }
}
''',
     [dict(name="basic", args=["2"], inputs={"input.txt": "ENTER A1\nENTER B2\nENTER C3\nCOUNT\nLIST\nEXIT A1\nLIST\nEXIT A1\n"}),
      dict(name="duplicate-enter", args=["3"], inputs={"input.txt": "ENTER X9\nENTER X9\nCOUNT\n"}),
      dict(name="empty-list", args=["2"], inputs={"input.txt": "LIST\nCOUNT\n"})],
     _parking_expect, interface="file+args")

def _chat_expect(args, inputs):
    users = set()
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "JOIN":
            users.add(p[1])
        elif p[0] == "LEAVE":
            users.discard(p[1])
        elif p[0] == "SEND" and p[1] in users:
            out.append(f"{p[1]}: {' '.join(p[2:])}")
    return (out_lines(out), None)

task("svc-16-chat-room", "small-services", "medium", "Chat room service",
     "Read `input.txt`: `JOIN name` (add user, no output), `LEAVE name` "
     "(remove, no output), `SEND name <text...>` (if name is currently "
     "joined, print `name: text`; otherwise print nothing).",
     LINES_FN + r'''
let mut users: list<string> = []
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "JOIN" {
        if users.contains(parts[1]) == false { users.push(parts[1]) }
    } else if parts[0] == "LEAVE" {
        let mut kept: list<string> = []
        for u in users {
            if u != parts[1] { kept.push(u) }
        }
        users = kept
    } else if parts[0] == "SEND" {
        if users.contains(parts[1]) {
            let mut text = ""
            for i in 2..parts.len() {
                if i > 2 { text += " " }
                text += parts[i]
            }
            print("${parts[1]}: ${text}")
        }
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "JOIN ana\nSEND ana hello all\nSEND bob hi\nJOIN bob\nSEND bob hey ana\nLEAVE ana\nSEND ana again\n"}),
      dict(name="send-before-join", args=[], inputs={"input.txt": "SEND x hi\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _chat_expect, interface="file")

def _quiz_expect(args, inputs):
    ls = lines_of(inputs["input.txt"])
    if not ls:
        return ("", None)
    key = ls[0].split()[1:]
    idx = 0
    correct = 0
    out = []
    for ln in ls[1:]:
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ANSWER":
            ok = idx < len(key) and p[1] == key[idx]
            if ok:
                correct += 1
            out.append(b(ok))
            idx += 1
        elif p[0] == "SCORE":
            out.append(f"{correct}/{idx}")
    return (out_lines(out), None)

task("svc-17-quiz-score", "small-services", "medium", "Quiz scoring service",
     "Read `input.txt`: the first line is `KEY ans1 ans2 ...` (the "
     "correct answers). Then commands: `ANSWER x` (print `true` if x "
     "matches the next key answer in order, else `false`; advances to "
     "the next question), `SCORE` (print `correct/answered`).",
     LINES_FN + r'''
let ls = input_lines()
if ls.len() > 0 {
    let key = ls[0].split(" ")
    let mut idx = 0
    let mut correct = 0
    for li in 1..ls.len() {
        let line = ls[li]
        if line.trim() == "" { continue }
        let parts = line.split(" ")
        if parts[0] == "ANSWER" {
            let mut ok = false
            if 1 + idx < key.len() && parts[1] == key[1 + idx] { ok = true }
            if ok { correct += 1 }
            print(ok)
            idx += 1
        } else if parts[0] == "SCORE" {
            print("${correct}/${idx}")
        }
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "KEY A B C\nANSWER A\nANSWER X\nSCORE\nANSWER C\nSCORE\n"}),
      dict(name="no-answers", args=[], inputs={"input.txt": "KEY A B\nSCORE\n"}),
      dict(name="empty-file", args=[], inputs={"input.txt": ""})],
     _quiz_expect, interface="file")

def _stopwatch_expect(args, inputs):
    running = False
    start = 0
    lap_base = 0
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        t = int(p[1])
        if p[0] == "START" and not running:
            running, start, lap_base = True, t, t
        elif p[0] == "STOP" and running:
            out.append(str(t - start)); running = False
        elif p[0] == "LAP" and running:
            out.append(str(t - lap_base)); lap_base = t
    return (out_lines(out), None)

task("svc-18-stopwatch", "small-services", "medium", "Stopwatch log processor",
     "Read `input.txt` timed commands (integer seconds): `START t` "
     "(begin if not running), `STOP t` (if running, print elapsed "
     "t - start and stop), `LAP t` (if running, print t - last_lap and "
     "reset the lap marker). Commands that don't apply are ignored.",
     LINES_FN + r'''
let mut running = false
let mut start = 0
let mut lap_base = 0
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    let t = int(parts[1])
    if parts[0] == "START" && running == false {
        running = true
        start = t
        lap_base = t
    } else if parts[0] == "STOP" && running {
        print(t - start)
        running = false
    } else if parts[0] == "LAP" && running {
        print(t - lap_base)
        lap_base = t
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "START 0\nLAP 10\nLAP 25\nSTOP 40\n"}),
      dict(name="double-start", args=[], inputs={"input.txt": "START 5\nSTART 9\nSTOP 10\n"}),
      dict(name="restart", args=[], inputs={"input.txt": "START 0\nSTOP 3\nSTART 10\nLAP 14\nSTOP 20\n"})],
     _stopwatch_expect, interface="file")

def _flags_expect(args, inputs):
    flags = {}
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "ENABLE":
            flags[p[1]] = True
        elif p[0] == "DISABLE":
            flags[p[1]] = False
        elif p[0] == "CHECK":
            out.append(b(flags.get(p[1], False)))
    return (out_lines(out), None)

task("svc-19-feature-flags", "small-services", "easy", "Feature flags service",
     "Read `input.txt`: `ENABLE name`, `DISABLE name` (no output), "
     "`CHECK name` (print `true` if the flag is enabled, else `false`; "
     "unknown flags are disabled).",
     LINES_FN + r'''
let mut flags: map<string, bool> = {}
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "ENABLE" {
        flags[parts[1]] = true
    } else if parts[0] == "DISABLE" {
        flags[parts[1]] = false
    } else if parts[0] == "CHECK" {
        if parts[1] in flags { print(flags[parts[1]]) } else { print(false) }
    }
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "CHECK dark\nENABLE dark\nCHECK dark\nDISABLE dark\nCHECK dark\nCHECK other\n"}),
      dict(name="enable-twice", args=[], inputs={"input.txt": "ENABLE x\nENABLE x\nCHECK x\n"}),
      dict(name="empty", args=[], inputs={"input.txt": ""})],
     _flags_expect, interface="file",
     python=r'''flags = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ENABLE": flags[p[1]] = True
    elif p[0] == "DISABLE": flags[p[1]] = False
    elif p[0] == "CHECK": print(str(flags.get(p[1], False)).lower())
''')

def _lru_expect(args, inputs):
    from collections import OrderedDict
    cap = int(args[0])
    cache = OrderedDict()
    out = []
    for ln in lines_of(inputs["input.txt"]):
        if not ln.strip():
            continue
        p = ln.split(" ")
        if p[0] == "PUT":
            cache[p[1]] = p[2]
            cache.move_to_end(p[1])
            while len(cache) > cap:
                cache.popitem(last=False)
        elif p[0] == "GET":
            if p[1] in cache:
                cache.move_to_end(p[1])
                out.append(cache[p[1]])
            else:
                out.append("MISS")
    return (out_lines(out), None)

task("svc-20-lru-cache", "small-services", "hard", "LRU cache simulation",
     "Argument: capacity (positive int). Read `input.txt`: `PUT k v` "
     "(insert/update; evict the least recently used key if over "
     "capacity), `GET k` (print the value or `MISS`; a hit makes k the "
     "most recently used). Keys/values are single tokens.",
     LINES_FN + r'''
let cap = int(args[0])
let mut keys: list<string> = []
let mut vals: map<string, string> = {}
for line in input_lines() {
    if line.trim() == "" { continue }
    let parts = line.split(" ")
    if parts[0] == "PUT" {
        let mut kept: list<string> = []
        for k in keys {
            if k != parts[1] { kept.push(k) }
        }
        kept.push(parts[1])
        keys = kept
        vals[parts[1]] = parts[2]
        while keys.len() > cap { keys = keys.slice(1, keys.len()) }
    } else if parts[0] == "GET" {
        if parts[1] in vals && keys.contains(parts[1]) {
            print(vals[parts[1]])
            let mut kept: list<string> = []
            for k in keys {
                if k != parts[1] { kept.push(k) }
            }
            kept.push(parts[1])
            keys = kept
        } else {
            print("MISS")
        }
    }
}
''',
     [dict(name="basic", args=["2"], inputs={"input.txt": "PUT a 1\nPUT b 2\nGET a\nPUT c 3\nGET b\nGET c\nGET a\n"}),
      dict(name="miss", args=["2"], inputs={"input.txt": "GET x\n"}),
      dict(name="update-refreshes", args=["2"], inputs={"input.txt": "PUT a 1\nPUT b 2\nPUT a 9\nPUT c 3\nGET b\nGET a\n"})],
     _lru_expect, interface="file+args",
     python=r'''import sys
from collections import OrderedDict
cap = int(sys.argv[1])
cache = OrderedDict()
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "PUT":
        cache[p[1]] = p[2]
        cache.move_to_end(p[1])
        while len(cache) > cap: cache.popitem(last=False)
    elif p[0] == "GET":
        if p[1] in cache:
            cache.move_to_end(p[1]); print(cache[p[1]])
        else: print("MISS")
''')

# ============================================================ held-out

def _checksum_expect(args, inputs):
    return (str(sum(args[0].encode()) % 997) + "\n", None)

task("held-01-checksum", "data-structures", "medium", "ASCII checksum",
     "Argument: a single string without spaces. Print the sum of the "
     "ASCII codes of its characters, modulo 997.",
     r'''
import "raw"
let bytes = raw.from_string(args[0])
let mut total = 0
for i in 0..bytes.len() { total += bytes[i] }
print(total % 997)
''',
     [dict(name="basic", args=["hello"], inputs={}),
      dict(name="single", args=["A"], inputs={}),
      dict(name="digits", args=["abc123"], inputs={})],
     _checksum_expect, heldout=True)

def _ipv4_expect(args, inputs):
    s = args[0]
    parts = s.split(".")
    ok = len(parts) == 4
    if ok:
        for p in parts:
            if not p or not p.isdigit():
                ok = False
            elif len(p) > 1 and p.startswith("0"):
                ok = False
            elif int(p) > 255:
                ok = False
    return (b(ok) + "\n", None)

task("held-02-ipv4-validate", "small-services", "medium", "Validate IPv4 address",
     "Argument: a string. Print `true` if it is a valid dotted-quad IPv4 "
     "address: exactly four decimal parts separated by dots, each 0-255, "
     "with no leading zeros unless the part is exactly `0`, and no empty "
     "parts. Otherwise print `false`.",
     r'''
let parts = args[0].split(".")
let mut ok = parts.len() == 4
if ok {
    for p in parts {
        if p == "" {
            ok = false
        } else if p.len() > 1 && p.starts_with("0") {
            ok = false
        } else if int(p) > 255 {
            ok = false
        }
    }
}
print(ok)
''',
     [dict(name="valid", args=["192.168.0.1"], inputs={}),
      dict(name="leading-zero", args=["010.0.0.1"], inputs={}),
      dict(name="too-big", args=["256.1.1.1"], inputs={}),
      dict(name="three-parts", args=["1.2.3"], inputs={})],
     _ipv4_expect, heldout=True)

def _duration_expect(args, inputs):
    n = int(args[0])
    h = n // 3600
    m = (n % 3600) // 60
    s = n % 60
    return (f"{h}:{m:02d}:{s:02d}\n", None)

task("held-03-duration-format", "cli-tools", "easy", "Format duration H:MM:SS",
     "Argument: a non-negative integer number of seconds. Print it as "
     "`H:MM:SS` (hours unpadded, minutes and seconds two digits).",
     r'''
let n = int(args[0])
let h = n / 3600
let m = (n % 3600) / 60
let s = n % 60
let ms = if m < 10 { "0${m}" } else { str(m) }
let ss = if s < 10 { "0${s}" } else { str(s) }
print("${h}:${ms}:${ss}")
''',
     [dict(name="basic", args=["3661"], inputs={}),
      dict(name="under-hour", args=["125"], inputs={}),
      dict(name="zero", args=["0"], inputs={}),
      dict(name="big-hours", args=["90061"], inputs={})],
     _duration_expect, heldout=True)

def _roman_expect(args, inputs):
    vals = {"I": 1, "V": 5, "X": 10, "L": 50, "C": 100, "D": 500, "M": 1000}
    s = args[0]
    total = 0
    for i, ch in enumerate(s):
        v = vals[ch]
        if i + 1 < len(s) and vals[s[i + 1]] > v:
            total -= v
        else:
            total += v
    return (str(total) + "\n", None)

task("held-04-roman-to-int", "data-structures", "hard", "Roman numeral to integer",
     "Argument: a valid Roman numeral (uppercase, value 1..3999). Print "
     "its integer value.",
     SORTED_KEYS + r'''
let mut vals: map<string, int> = {}
vals["I"] = 1
vals["V"] = 5
vals["X"] = 10
vals["L"] = 50
vals["C"] = 100
vals["D"] = 500
vals["M"] = 1000
let cs = args[0].chars()
let mut total = 0
for i in 0..cs.len() {
    let v = vals[cs[i]]
    if i + 1 < cs.len() && vals[cs[i + 1]] > v {
        total -= v
    } else {
        total += v
    }
}
print(total)
''',
     [dict(name="basic", args=["MCMXCIV"], inputs={}),
      dict(name="subtractive", args=["IX"], inputs={}),
      dict(name="forty-nine", args=["XLIX"], inputs={}),
      dict(name="single", args=["VII"], inputs={})],
     _roman_expect, heldout=True)

def _wrap_expect(args, inputs):
    w = int(args[0])
    words = args[1:]
    lines = []
    cur = ""
    for word in words:
        if cur == "":
            cur = word
        elif len(cur) + 1 + len(word) <= w:
            cur += " " + word
        else:
            lines.append(cur)
            cur = word
    if cur != "":
        lines.append(cur)
    return (out_lines(lines), None)

task("held-05-word-wrap", "file-processing", "hard", "Greedy word wrap",
     "Arguments: a width w, then words. Greedily pack words onto lines "
     "of length at most w (words joined by single spaces; a word longer "
     "than w goes on its own line). Print the wrapped lines.",
     r'''
let w = int(args[0])
let mut cur = ""
for i in 1..args.len() {
    let word = args[i]
    if cur == "" {
        cur = word
    } else if cur.len() + 1 + word.len() <= w {
        cur += " " + word
    } else {
        print(cur)
        cur = word
    }
}
if cur != "" { print(cur) }
''',
     [dict(name="basic", args=["10", "the", "quick", "brown", "fox"], inputs={}),
      dict(name="long-word", args=["5", "abcdefghij", "hi"], inputs={}),
      dict(name="exact-fit", args=["5", "aa", "bb", "cc"], inputs={})],
     _wrap_expect, heldout=True)

def _matmul_expect(args, inputs):
    ls = [ln for ln in lines_of(inputs["input.txt"]) if ln.strip()]
    r1, c1 = (int(x) for x in ls[0].split())
    A = [[int(x) for x in ls[1 + i].split()] for i in range(r1)]
    r2, c2 = (int(x) for x in ls[1 + r1].split())
    B = [[int(x) for x in ls[2 + r1 + i].split()] for i in range(r2)]
    out = []
    for i in range(r1):
        row = []
        for j in range(c2):
            row.append(str(sum(A[i][k] * B[k][j] for k in range(c1))))
        out.append(" ".join(row))
    return (out_lines(out), None)

task("held-06-matrix-multiply", "numerical-kernels", "hard", "Matrix multiplication",
     "Read `input.txt`: first line `r1 c1`, then r1 lines of matrix A "
     "(c1 space-separated integers per line), then line `r2 c2`, then "
     "r2 lines of matrix B (c2 == r1's partner: c1 == r2). Print the "
     "product A*B, one row per line, values space-joined.",
     LINES_FN + JOIN + r'''
let lines = input_lines()
let first = lines[0].split(" ")
let r1 = int(first[0])
let c1 = int(first[1])
let second = lines[1 + r1].split(" ")
let c2 = int(second[1])
for i in 0..r1 {
    let mut outrow: list<int> = []
    for j in 0..c2 {
        let mut total = 0
        for k in 0..c1 {
            let a = int(lines[1 + i].split(" ")[k])
            let b = int(lines[2 + r1 + k].split(" ")[j])
            total += a * b
        }
        outrow.push(total)
    }
    print(join_space(outrow))
}
''',
     [dict(name="basic", args=[], inputs={"input.txt": "2 3\n1 2 3\n4 5 6\n3 2\n7 8\n9 10\n11 12\n"}),
      dict(name="identity", args=[], inputs={"input.txt": "2 2\n1 0\n0 1\n2 2\n5 6\n7 8\n"}),
      dict(name="one-by-one", args=[], inputs={"input.txt": "1 1\n6\n1 1\n7\n"})],
     _matmul_expect, heldout=True, interface="file")

# ============================================================== emitter

CONVENTIONS = """\
## Conventions (all tasks)

- Your program runs in a fresh working directory. Create exactly the
  entrypoint file named above (`solution.vt`, `solution.py`, or
  `solution.rs`); only that file is executed.
- Arguments are passed as command-line arguments (no quoting tricks:
  each argument is one argv entry). Booleans print as `true`/`false`.
- File inputs are read from `input.txt` in the working directory.
  Lines are separated by `\\n`; a trailing newline after the last line
  is optional and does not create an extra empty line. An empty file
  has zero lines.
- Print every result line with a trailing newline. Print nothing else
  to stdout. Exit code 0.
- No network access; everything is deterministic and local.
"""

ENTRYPOINT = {
    "args": "entrypoint must read its inputs from command-line arguments",
    "file": "entrypoint must read `input.txt` (and any arguments stated) "
            "from the working directory",
    "file+args": "entrypoint must read `input.txt` plus the stated "
                 "command-line arguments, both from the working directory / argv",
}


def example_block(t):
    case = t["cases"][0]
    stdout, outputs = t["expect"](case["args"], case["inputs"])
    parts = []
    if case["args"]:
        parts.append("Arguments: " + " ".join(case["args"]))
    if case["inputs"]:
        body = case["inputs"]["input.txt"]
        parts.append("input.txt:\n" + body.rstrip("\n"))
    parts.append("Expected stdout:\n" + (stdout.rstrip("\n") if stdout else "(nothing)"))
    if outputs:
        for name, content in outputs.items():
            parts.append(f"Expected {name}:\n" + content.rstrip("\n"))
    return "\n".join(parts)


def prompt_for(t):
    parts = [
        f"# {t['title']}",
        "",
        f"Task `{t['id']}` · category `{t['category']}` · difficulty `{t['difficulty']}`",
        "",
        "## Specification",
        "",
        t["spec"],
        "",
        "## Interface",
        "",
        "Create `solution.vt` (Vanta), `solution.py` (Python), or "
        f"`solution.rs` (Rust) in the working directory; the {ENTRYPOINT[t['interface']]}.",
        "",
        "## Example",
        "",
        example_block(t),
        "",
        CONVENTIONS,
    ]
    return "\n".join(parts)


def metadata_for(t):
    langs = ["vanta", "python", "rust"]
    lines = [
        f"id: {t['id']}",
        f"category: {t['category']}",
        f"difficulty: {t['difficulty']}",
        f"title: \"{t['title']}\"",
        "languages: [" + ", ".join(langs) + "]",
        "budgets:",
        "  agent_turn_seconds: 300",
        "  token_budget: 20000",
        "  case_timeout_seconds: 10",
        "  repair_turns_recommended: 3",
        f"interface: {t['interface']}",
        "deterministic: true",
        "network: none",
    ]
    if t["python"]:
        lines.append("reference_python: true")
    if t["rust"]:
        lines.append("reference_rust: true")
    if t["float_tol"]:
        lines.append(f"float_tol: {t['float_tol']}")
    return "\n".join(lines) + "\n"


def cases_for(t):
    out = {"schema": 1, "task_id": t["id"]}
    if t["float_tol"]:
        out["float_tol"] = t["float_tol"]
    cases = []
    for c in t["cases"]:
        stdout, outputs = t["expect"](c["args"], c["inputs"])
        entry = {"name": c["name"], "args": c["args"], "inputs": c["inputs"],
                 "stdout": stdout, "exit_code": 0}
        if outputs:
            entry["outputs"] = outputs
        cases.append(entry)
    out["cases"] = cases
    return out


def emit(t, base):
    d = os.path.join(base, t["id"])
    os.makedirs(os.path.join(d, "tests"), exist_ok=True)
    os.makedirs(os.path.join(d, "reference"), exist_ok=True)
    with open(os.path.join(d, "prompt.md"), "w") as f:
        f.write(prompt_for(t))
    with open(os.path.join(d, "metadata.yaml"), "w") as f:
        f.write(metadata_for(t))
    with open(os.path.join(d, "reference", "solution.vt"), "w") as f:
        f.write(t["vanta"].lstrip("\n"))
        if not t["vanta"].endswith("\n"):
            f.write("\n")
    if t["python"]:
        with open(os.path.join(d, "reference", "solution.py"), "w") as f:
            f.write(t["python"])
            if not t["python"].endswith("\n"):
                f.write("\n")
    if t["rust"]:
        with open(os.path.join(d, "reference", "solution.rs"), "w") as f:
            f.write(t["rust"])
            if not t["rust"].endswith("\n"):
                f.write("\n")
    with open(os.path.join(d, "tests", "cases.json"), "w") as f:
        json.dump(cases_for(t), f, indent=2)
        f.write("\n")


def main():
    if os.path.exists(TASKS_DIR):
        shutil.rmtree(TASKS_DIR)
    held = os.path.join(TASKS_DIR, "heldout")
    os.makedirs(held)
    counts = {}
    n_py = n_rs = 0
    for t in TASKS:
        emit(t, held if t["heldout"] else TASKS_DIR)
        if not t["heldout"]:
            counts[t["category"]] = counts.get(t["category"], 0) + 1
        if t["python"]:
            n_py += 1
        if t["rust"]:
            n_rs += 1
    total = sum(counts.values())
    print(f"tasks: {total} (+{sum(1 for t in TASKS if t['heldout'])} heldout)")
    for k in sorted(counts):
        print(f"  {k}: {counts[k]}")
    print(f"python refs: {n_py}, rust refs: {n_rs}")


if __name__ == "__main__":
    main()





