#!/usr/bin/env python3
"""Generate the parquet test fixtures from known values.

Uses pyarrow when available (the normal path, mirroring packages/onnx's
generator tools). The fixtures are small files with fixed contents so the
Vanta reader tests can assert exact values:

  plain.parquet   PLAIN encoding, uncompressed, optional fields with nulls
  snappy.parquet  PLAIN encoding, SNAPPY compressed pages
  dict.parquet    dictionary-encoded (RLE_DICTIONARY), uncompressed
  pages.parquet   PLAIN with tiny data pages (several pages per column)

Run:  python3 tools/gen_fixtures.py
"""
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(os.path.dirname(HERE), "testdata")


def main():
    try:
        import pyarrow as pa
        import pyarrow.parquet as pq
    except ImportError:
        sys.exit("pyarrow is required to generate fixtures: pip install pyarrow")

    os.makedirs(OUT, exist_ok=True)

    plain = pa.table({
        "i32": pa.array([1, -2, 300, None], type=pa.int32()),
        "i64": pa.array([10, None, -9999999999, 42], type=pa.int64()),
        "f": pa.array([1.5, -2.25, None, 0.0], type=pa.float32()),
        "d": pa.array([3.25, None, -0.5, 1e10], type=pa.float64()),
        "b": pa.array([True, False, None, True], type=pa.bool_()),
        "s": pa.array(["ada", "grace", None, "héllo"], type=pa.string()),
    })
    pq.write_table(
        plain, os.path.join(OUT, "plain.parquet"),
        compression=None, use_dictionary=False,
        data_page_version="1.0", write_statistics=True,
    )
    pq.write_table(
        plain, os.path.join(OUT, "snappy.parquet"),
        compression="snappy", use_dictionary=False,
        data_page_version="1.0", write_statistics=False,
    )

    # Dictionary-encoded: repeated values in the int and string columns.
    dicty = pa.table({
        "n": pa.array([7, 7, 9, None, 7], type=pa.int32()),
        "word": pa.array(["x", "yy", "x", "zz", "yy"], type=pa.string()),
    })
    pq.write_table(
        dicty, os.path.join(OUT, "dict.parquet"),
        compression=None, use_dictionary=True,
        data_page_version="1.0", write_statistics=False,
    )
    # Tiny pages: several data pages per column chunk (300 rows).
    many = pa.table({
        "i": pa.array([k - 150 for k in range(300)], type=pa.int64()),
        "s": pa.array([None if k % 97 == 0 else "row%d" % k for k in range(300)], type=pa.string()),
    })
    pq.write_table(
        many, os.path.join(OUT, "pages.parquet"),
        compression=None, use_dictionary=False,
        data_page_version="1.0", write_statistics=False,
        data_page_size=48,
    )
    print("wrote", sorted(os.listdir(OUT)))


if __name__ == "__main__":
    main()
