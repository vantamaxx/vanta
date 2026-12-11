#!/usr/bin/env python3
"""Python driver for the vmath example extension (examples/pyext/vmath.vt).

Build the extension first, e.g.:

    vanta build --opt --lib --python examples/pyext/vmath.vt -o /tmp/vmath-build/vmath
    python3 examples/pyext/driver.py /tmp/vmath-build

With no argument the driver's own directory is searched for the module.
NumPy checks are skipped cleanly when NumPy is not installed; the
extension itself never needs NumPy to build or run.
"""

import os
import sys
from array import array

mod_dir = sys.argv[1] if len(sys.argv) > 1 else os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, mod_dir)

import vmath  # noqa: E402


def main():
    # Top-level statements ran once at import (counter starts at 42).
    assert vmath.next_counter() == 43
    assert vmath.next_counter() == 44

    # Deep recursion (big-stack worker thread) and keyword arguments.
    assert vmath.sum_to(100000) == 5000050000
    assert vmath.add(a=19, b=23) == 42
    assert vmath.add(19, b=23) == 42
    assert vmath.dot([1.0, 2.0], ys=[3.0, 4.0]) == 11.0

    # Scalars, strings, lists, structs.
    assert vmath.add(19, 23) == 42
    assert vmath.dot([1.0, 2.0, 3.0], [4.0, 5.0, 6.0]) == 32.0
    assert vmath.greet("vanta") == "hello, vanta!"
    assert vmath.make_pair(7) == {"a": 7, "b": 10.5, "label": "pair"}
    assert vmath.pair_score({"a": 7, "b": 10.5, "label": "pair"}) == 17.5
    assert vmath.shout_all(["a", "b"]) == ["a!", "b!"]
    assert vmath.any_true([False, True]) is True
    assert vmath.any_true([]) is False
    assert vmath.ints([1, 2, 3]) == array("q", [1, 2, 3])

    # Compound types.
    assert vmath.increment_maybe(41) == 42
    assert vmath.increment_maybe(None) is None
    assert vmath.first_or([5, 6]) == 5
    assert vmath.first_or(None) == -1
    assert vmath.swap_pair((3, "x")) == ("x", 3)
    assert vmath.safe_div(10, 2) == 5
    try:
        vmath.safe_div(1, 0)
    except RuntimeError as exc:
        assert "division by zero" in str(exc), exc
    else:
        raise AssertionError("expected RuntimeError from Err result")
    assert vmath.total3([1.0, 2.0, 3.0]) == 6.0
    try:
        vmath.total3([1.0, 2.0])
    except TypeError:
        pass
    else:
        raise AssertionError("expected TypeError for wrong fixed length")
    assert vmath.table_total({"a": 1, "b": 2, "c": 100}) == 3
    assert vmath.area(("Circle", 2.0)) == 12.0
    assert vmath.area(("Rect", 3.0, 4.0)) == 12.0
    assert vmath.area("Dot") == 0.0
    assert vmath.score_pairs([{"a": 1, "b": 1.5, "label": "x"}, {"a": 2, "b": 2.5, "label": "y"}]) == 7.0
    assert vmath.flatten([[1, 2], [], [3]]) == [1, 2, 3]
    tree = {"v": 1, "kids": [{"v": 2, "kids": []}, {"v": 3, "kids": [{"v": 4, "kids": []}]}]}
    assert vmath.count_nodes(tree) == 4
    assert vmath.leaf(7) == {"v": 7, "kids": []}
    assert vmath.big_add(10**40, 5) == 10**40 + 5
    assert vmath.big_add("12345678901234567890", 1) == 12345678901234567891
    assert vmath.big_fact(25) == 15511210043330985984000000
    try:
        vmath.big_add("not-a-number", 1)
    except ValueError:
        pass
    else:
        raise AssertionError("expected ValueError for invalid bigint")
    from decimal import Decimal

    assert vmath.price2(Decimal("19.99")) == Decimal("39.98")
    assert vmath.price2("0.1") == Decimal("0.2")
    assert vmath.price2(1.5) == Decimal("3.0")
    assert vmath.apply_twice(lambda v: v * 10, 5) == 100
    # Re-entrant calls from inside a callback run inline (no deadlock).
    assert vmath.apply_twice(lambda v: vmath.add(v, 1), 5) == 12
    assert vmath.sum_with([1, 2, 3], lambda v: v * v) == 14
    try:
        vmath.apply_twice(lambda v: 1 / 0, 1)
    except ZeroDivisionError:
        pass
    else:
        raise AssertionError("expected ZeroDivisionError from callback")
    try:
        vmath.price2("1.2.3")
    except ValueError:
        pass
    else:
        raise AssertionError("expected ValueError for invalid decimal")

    # Vanta throws surface as RuntimeError (they do not kill the process).
    try:
        vmath.dot([1.0], [1.0, 2.0])
    except RuntimeError as exc:
        assert "length mismatch" in str(exc), exc
    else:
        raise AssertionError("expected RuntimeError for length mismatch")

    # Arity / keyword misuse is a Python TypeError.
    for call in (
        lambda: vmath.add(1),
        lambda: vmath.add(1, 2, 3),
        lambda: vmath.add(1, a=2),
        lambda: vmath.add(1, 2, c=3),
        lambda: vmath.add(),
    ):
        try:
            call()
        except TypeError:
            pass
        else:
            raise AssertionError("expected TypeError")

    # Concurrent calls from many threads are serialized safely (the GIL
    # is released during each call, so threads interleave).
    from concurrent.futures import ThreadPoolExecutor

    def work(i):
        return vmath.add(i, 1), vmath.dot([1.0, 2.0], [3.0, 4.0]), vmath.greet("t")

    with ThreadPoolExecutor(max_workers=8) as pool:
        for i, (a, d, g) in enumerate(pool.map(work, range(200))):
            assert a == i + 1 and d == 11.0 and g == "hello, t!", (i, a, d, g)

    try:
        import numpy as np
    except ImportError:
        print("numpy not available: buffer checks skipped")
        print("vmath driver ok")
        return

    # Contiguous float64 buffers are viewed zero-copy for both
    # array<f64> and list<float> parameters.
    x = np.array([1.0, 2.0, 3.0])
    y = np.array([4.0, 5.0, 6.0])
    assert vmath.dot_array(x, y) == 32.0
    assert vmath.dot(x, y) == 32.0

    # Zero-copy proof: an in-place Vanta update is visible in the caller's
    # NumPy buffer (and in an array.array, which is also a buffer).
    vmath.scale_in_place(x, 10.0)
    assert x.tolist() == [10.0, 20.0, 30.0], x
    a = array("d", [1.0, 2.0])
    vmath.scale_in_place(a, 5.0)
    assert a == array("d", [5.0, 10.0]), a

    # A function that may grow its argument gets a copy, never a borrowed
    # view: the push is safe and the caller's buffer is untouched.
    g = np.array([1.0, 2.0])
    assert vmath.push_back(g, 3.0) == 3.0
    assert g.tolist() == [1.0, 2.0], g

    # Non-contiguous buffers take the copy fallback and still compute.
    strided = np.array([1.0, 2.0, 3.0, 4.0])[::2]
    assert vmath.dot_array(strided, np.array([10.0, 20.0])) == 70.0
    reversed_view = np.array([1.0, 2.0, 3.0])[::-1]
    assert vmath.dot_array(reversed_view, np.array([10.0, 20.0, 30.0])) == 100.0

    # A different dtype takes the converting sequence copy fallback.
    assert vmath.dot_array(np.array([1, 2], dtype=np.float32), np.array([3, 4], dtype=np.float32)) == 11.0

    # int64 buffers round-trip; the result is an array.array whose buffer
    # NumPy can view without a copy.
    out = vmath.ints(np.array([5, 6], dtype=np.int64))
    assert out == array("q", [5, 6]), out
    assert np.asarray(out).tolist() == [5, 6]

    print("numpy buffer checks passed")
    print("vmath driver ok")


if __name__ == "__main__":
    main()
