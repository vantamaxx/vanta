# xml

A small XML parser and writer: a document becomes a tree of `Node`s
(`document` / `element` / `text` / `cdata` / `comment` / `decl` / `pi` /
`doctype`), with attributes, entities and character references decoded,
and writing escapes text and attribute values.

```
vanta get xml
```

## Usage

```vanta
import "xml"

let doc = xml.parse("<cfg><host>localhost</host><port ssl=\"no\">8080</port></cfg>").unwrap()
print(xml.attr(xml.child(xml.find_first(doc, "port").unwrap(), "ssl") ?? "?", "ssl") ?? "?")
for h in xml.find_all(doc, "host") {
    print(xml.text_content(h))
}
print(xml.write_pretty(doc, "  "))
```

| Function | Meaning |
| --- | --- |
| `parse(text)` | `Result<Node, XmlError>`; single root element, no non-whitespace text outside it |
| `parse_fragment(text)` | any top-level mix (multiple roots, top-level text) |
| `element(tag, attrs, children)`, `element_with_text(tag, attrs, s)`, `text_node(s)`, `cdata_node(s)`, `comment_node(s)`, `decl_node(inner)` | constructors |
| `attr(node, name) -> string?` | attribute or none |
| `find_all(node, tag)` / `find_first(node, tag) -> Node?` | descendants in document order, including `node` itself when it matches |
| `children(node, tag)` / `child(node, tag) -> Node?` | direct child elements only |
| `text_content(node)` | all descendant text + CDATA, concatenated |
| `direct_text(node)` | only direct text/CDATA children |
| `write(node)` | compact serialization with escaping; empty elements as `<tag/>` |
| `write_pretty(node, indent)` | one element per line; text-only elements stay inline |
| `escape_text(s)` / `escape_attr(s)` | `&` `<` `>` (and quotes for attributes) |

Notes and limits:

- Supported markup: `<?xml ...?>` declaration, processing instructions,
  `<!DOCTYPE ...>` including an internal `[ ... ]` subset, comments,
  CDATA, self-closing tags, single- or double-quoted attributes. The five
  predefined entities plus `&#123;` / `&#x7B;` character references are
  decoded; unknown entities are errors.
- Namespaces are *not* resolved: `n:tag` and `xmlns:n` are plain names.
- Errors carry 1-based line/column: mismatched or unterminated tags,
  duplicate attributes, unquoted attribute values, text outside the root,
  multiple roots (`parse` only), and unterminated comment/CDATA/PI.
- The writer throws rather than emit invalid XML when a comment contains
  `--` or a CDATA section contains `]]>`.
- Attribute order on output is sorted by name (maps are key-sorted), so
  `write(parse(x))` may reorder attributes relative to `x`.

See `examples/config.vt` for reading and rewriting a config document.
