// Rust original (logic only; the Vanta version never touches the
// network — raw response text in, classification out).

struct Request {
    method: String,
    url: String,
    body: String,
}

fn build_request(path: &str) -> Request {
    Request {
        method: "GET".to_string(),
        url: format!("http://example.test{}", path),
        body: String::new(),
    }
}

fn parse_status(line: &str) -> i64 {
    line.split(' ').nth(1).unwrap().parse().expect("checked int conversion")
}

fn classify(status: i64) -> &'static str {
    if (200..300).contains(&status) {
        "ok"
    } else if status == 429 || status >= 500 {
        "retry"
    } else {
        "fatal"
    }
}

fn handle(raw: &str) -> String {
    let lines: Vec<&str> = raw.split('\n').collect();
    let kind = classify(parse_status(lines[0]));
    if kind == "ok" {
        format!("body: {}", lines[2])
    } else {
        kind.to_string()
    }
}

fn main() {
    let req = build_request("/items?page=2");
    println!("{} {}", req.method, req.url);
    println!("{}", handle("HTTP/1.1 200 OK\ncontent-length: 2\nok"));
    println!("{}", handle("HTTP/1.1 503 Unavailable\n\n"));
    println!("{}", handle("HTTP/1.1 404 Missing\n\n"));
}
