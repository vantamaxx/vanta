# pdf

Minimal PDF writer + text extraction in pure Vanta.

```vanta
import "pdf"

let mut doc = pdf.new()
doc = pdf.text(doc, 72.0, 720.0, 14.0, "Hello, PDF")
doc = pdf.line(doc, 72.0, 700.0, 300.0, 700.0)
pdf.write(doc, "out.pdf")
let text = pdf.extract_text(pdf.read("out.pdf"))
```

Coordinates are PDF points from the bottom-left (612×792 Letter by
default). Content streams are uncompressed and deterministic.
`extract_text` reads literal `(...) Tj` strings from uncompressed
streams (what this writer emits); FlateDecode-compressed PDFs yield
no text rather than an error — documented limit. Text is
ASCII-sanitized (`(`/`)`/`\` escaped, non-ASCII becomes `?`).
For rich plotting PDFs see `packages/plot` (`write_pdf`).
