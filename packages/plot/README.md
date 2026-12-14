# plot

Publication-quality figures from pure Vanta: multipanel layouts, line /
scatter / bar / histogram / box / quiver series, shaded 3-D surfaces,
and deterministic SVG, PNG and HTML exports. Stdlib only (`math`, `io`,
`raw`); no other package imports. Runs on every backend.

```
vanta get plot
```

## Quick start

```vanta
import "plot"
import "io"

let mut xs: list<float> = []
let mut ys: list<float> = []
for i in 0..101 {
    let t = float(i) * 0.1
    xs.push(t)
    ys.push(math.sin(t))   // import "math" in real code
}

let mut f = plot.figure(800, 500)
f = plot.with_title(f, "Decay")
f = plot.set_panel(f, 0, "A. Oscillation", "time (s)", "amplitude")
f = plot.add_line(f, 0, xs, ys, "sin(t)")
f = plot.add_scatter(f, 0, [1.57], [1.0], "peak")
f = plot.annotate(f, 0, 1.57, 1.05, "peak")

io.write_file("fig.svg", plot.svg(f))     // paper-ready SVG
io.write_file("fig.png", plot.png(f))     // raster PNG (bytes as string)
io.write_file("fig.html", plot.html(f))   // inline SVG + hover tooltips
```

Builders are copy-returning (`f = plot.add_line(f, ...)`), so figures are
immutable values and output is byte-for-byte deterministic for a given
figure.

## Figure and panel API

- `figure(width, height)` / `figure_grid(width, height, rows, cols)` —
  canvases in pixels; `rows * cols` panels are pre-created.
- `with_title(f, s)`, `with_desc(f, s)` — figure title; text alternative
  (see Accessibility).
- `set_panel(f, idx, title, xlabel, ylabel)`, `set_xlim`, `set_ylim`,
  `set_legend(f, idx, show)`, `annotate(f, idx, x, y, text)` (data
  coordinates, clamped inside the panel).
- Series constructors, appended with `add(f, idx, s)` or the `add_*`
  wrappers: `line`, `scatter`, `bar`, `hist(data, bins, label)`,
  `box(data, label)`, `boxes(groups, cats, label)`, `quiver(xs, ys, us,
  vs, label)`, `surface(xs, ys, zs, label)`, `wireframe(...)`.
  `with_color(s, "#RRGGBB")` overrides the per-series palette colour.
- Statistics helpers: `hist_counts(data, bins)`, `quartiles(data)`,
  `box_stats(data)` (Tukey 1.5·IQR whiskers, outliers listed),
  `auto_range(values)`.

Axis ranges are auto-computed per panel (5% padding, snapped outward to
nice 1/2/5 tick steps). Empty series fall back to a 0–1 axis, constant
series expand around the constant, bar/histogram axes include zero, and
non-finite points are skipped (an isolated finite point in a line series
draws as a dot). Huge magnitudes format via `str()` fallback instead of
overflowing.

## Exports

| Function | Output |
| --- | --- |
| `svg(f)` | Deterministic SVG document (`write_svg` convenience). Primary, paper-ready export. |
| `png(f)` | PNG bytes as a string (`write_png`, `write_pdf` (vector PDF, Helvetica, ASCII-sanitized text)). Valid RGB PNG; see Limits. |
| `html(f)` | Standalone page: inline SVG, hover tooltips (`data-tip`, native `<title>` in SVG too), series groups carry `data-series` ids. |
| `dashboard_html(f, title)` | `html` plus a toolbar: one checkbox per series toggling its SVG group, and a Download-SVG button. Static JS wiring — the page never talks to a server. |
| `animated_html(frames, title, fps)` | Steps precomputed `Figure`s in the browser with `requestAnimationFrame`, with play/pause and a scrub slider. Frames are computed by the *caller* in Vanta (e.g. a simulation loop); the browser only cycles visibility. |

## Accessibility

- Default series colours are the Okabe–Ito colourblind-safe palette
  (`#E69F00 #56B4E9 #009E73 #F0E442 #0072B2 #D55E00 #CC79A7`), cycling
  per series within a panel. Colour is never the only encoding: series
  can be distinguished by marker/shape choices (line vs scatter vs bar)
  and every series may carry a text label.
- Every SVG carries `role="img"`, an `aria-label`, a `<title>`, and a
  `<desc>` text alternative. Set one explicitly with
  `plot.with_desc(f, "...")`; otherwise a summary is generated from the
  figure/panel titles and series kinds and labels (a generated summary
  cannot describe the data values themselves — write a real description
  for published figures).
- HTML pages repeat the description as visible text under the heading.

## Examples

From `packages/plot/` (or after `vanta get plot`):

```sh
vanta run examples/multipanel.vt out.svg     # 2x3 paper figure: lines, scatter,
                                             # bars, histogram, boxes, surface
vanta run examples/animated.vt out.html      # pendulum RK4 in Vanta, 160
                                             # frames stepped by rAF in-browser
vanta run examples/dashboard.vt out.html     # climate dashboard: toggles +
                                             # tooltips, static JS only
```

Each example takes an optional output-path argument.

## Limits (honest)

- **LaTeX-ish labels pass through literally.** `$x^2$`, `\alpha` etc.
  are *text*: `$`, `\` and `{}` are shown as-is (only the five XML
  characters `& < > " '` are escaped). There is no TeX typesetting.
- **PNG has no text.** Titles, labels, ticks and legends are not
  rasterised (there is no font engine); axes, gridlines and data are.
  Use SVG when labels matter. In PNG, surface shading degrades to a
  wireframe and quiver arrowheads to plain shafts.
- **PNG compression is stored-deflate.** The Vanta stdlib has no
  gzip/zlib module (`docs/api.md`), so IDAT uses zlib stored blocks:
  valid, deterministic PNGs, roughly raw-size. CRC32 and Adler-32 are
  implemented in-package and verified in the tests (signature, IHDR,
  IEND, and a zlib round-trip during development).
- **3-D is simple perspective**, fixed azimuth/elevation, painter-sorted
  faces shaded by height. No orbit controls, no hidden-surface rigor
  beyond the painter sort, and a surface panel's axes show the grid-x
  range horizontally and the z range vertically (the y grid axis has no
  separate axis).
- **Quiver scale** maps vector tips through the panel's independent
  x/y scales, so arrow angles are those of the *mapped* endpoints.
- **Tick labels** are decimal (no scientific notation except the
  `str()` fallback beyond 1e12). Numbers in coordinates are fixed to
  two decimals for determinism.
- Dashboard/animation interactivity is browser-side only: hover
  tooltips, series toggles, frame stepping. There is no live data
  binding back to Vanta.

## Tests

`vanta test packages/plot` — SVG structure/escaping/determinism, empty /
constant / huge / non-finite edge cases, histogram and quartile maths,
PNG signature + IHDR + IEND, HTML script/tooltip/animation/dashboard
wiring, surface/quiver/box rendering.
