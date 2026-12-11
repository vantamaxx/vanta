# Spec: GET the URL in argv[1] (assumed present, plain http) and
# print "<status> <body length>". Body is assumed ASCII, so Vanta's
# rune length equals the byte length the other versions report.
# Example: python3 httpget.py http://127.0.0.1:8000/

import sys
import urllib.request

with urllib.request.urlopen(sys.argv[1]) as r:
    body = r.read()
print(f"{r.status} {len(body)}")
