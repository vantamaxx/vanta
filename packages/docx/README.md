# docx

Minimal Word documents: write paragraphs to `.docx`, read them back.

```vanta
import "docx"

docx.write_docx("out.docx", ["Hello & <world>", "Second para"])
let paras = docx.read_docx("out.docx")   // -> list<string>
```

Writer emits stored (uncompressed) ZIP entries with the standard
content-types/rels/document parts. Reader accepts stored and
deflated (method 8, via the in-package inflate) entries and extracts
`<w:t>` runs per paragraph. No styles/tables/images — paragraphs of
plain text only, by design. Fixtures in `testdata/` are deflated
ZIPs generated with Python's zipfile.
