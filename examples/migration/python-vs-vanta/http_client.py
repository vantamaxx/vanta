# Python original (logic only; the Vanta version never touches the
# network — raw response text in, classification out).

import urllib.parse


def build_request(path: str) -> dict:
    return {
        "method": "GET",
        "url": "http://example.test" + path,
        "body": "",
    }


def parse_status(line: str) -> int:
    return int(line.split(" ")[1])


def classify(status: int) -> str:
    if 200 <= status < 300:
        return "ok"
    if status == 429 or status >= 500:
        return "retry"
    return "fatal"


def handle(raw: str) -> str:
    lines = raw.split("\n")
    kind = classify(parse_status(lines[0]))
    if kind == "ok":
        return "body: " + lines[2]
    return kind


if __name__ == "__main__":
    req = build_request("/items?page=2")
    print(req["method"], urllib.parse.urlparse(req["url"]).path)
    print(handle("HTTP/1.1 200 OK\ncontent-length: 2\nok"))
    print(handle("HTTP/1.1 503 Unavailable\n\n"))
    print(handle("HTTP/1.1 404 Missing\n\n"))
