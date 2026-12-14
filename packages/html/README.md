# html

Forgiving HTML parsing to a DOM-lite tree — never throws on malformed
markup (void elements, mismatched/unclosed tags recovered, comments
and doctypes skipped, `<script>`/`<style>` treated as raw text).

```vanta
import "html"

let doc = html.parse("<html><body><a href=\"/x\">link</a></body></html>")
let a = html.find_first(doc, "a")
match a {
    Some(n) => { print(html.attr(n, "href"), html.text_content(n)) },
    none => { print("no link") },
}
```

API: `parse`, `find_all`, `find_first`, `find_by_id`, `attr`, `text_content`,
`own_text`. This is not a browser-grade HTML5 parser (no foster-parenting
or adoption-agency; implied html/head/body are not synthesized). See
`html_test.vt` for the recovery rules in action.
