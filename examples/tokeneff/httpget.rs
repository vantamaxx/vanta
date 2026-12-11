// Spec: GET the URL in argv[1] (assumed present, plain http) and
// print "<status> <body length>". Body is assumed ASCII, so Vanta's
// rune length equals the byte length the other versions report.
// Example: ./httpget http://127.0.0.1:8000/
// Rust std has no HTTP client, so this speaks HTTP/1.0 over TcpStream.

use std::io::{Read, Write};
use std::net::TcpStream;

fn main() {
    let url = std::env::args().nth(1).unwrap();
    let rest = url.strip_prefix("http://").unwrap();
    let (host, path) = match rest.find('/') {
        Some(i) => (&rest[..i], &rest[i..]),
        None => (rest, "/"),
    };
    let mut stream = TcpStream::connect(host).unwrap();
    write!(
        stream,
        "GET {} HTTP/1.0\r\nHost: {}\r\nConnection: close\r\n\r\n",
        path, host
    )
    .unwrap();
    let mut raw = String::new();
    stream.read_to_string(&mut raw).unwrap();
    let status = raw.split_whitespace().nth(1).unwrap();
    let body = raw.split("\r\n\r\n").nth(1).unwrap_or("");
    println!("{} {}", status, body.len());
}
