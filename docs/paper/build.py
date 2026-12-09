#!/usr/bin/env python3
"""Render paper.md to paper.html (then pdf.mjs prints it to PDF).

Needs: pip install markdown pillow. Run from anywhere: python3 docs/paper/build.py
"""
import re
import sys
from pathlib import Path

import markdown
from PIL import Image

HERE = Path(__file__).resolve().parent
SRC = HERE / "paper.md"
OUT = HERE / "paper.html"


def crop(name: str) -> str:
    """Figures are cropped when they are made (figures.py); use them as is."""
    return name

CSS = """
@page { size: A4; margin: 24mm 20mm 26mm 20mm; }
:root {
  --ink: #15171a; --muted: #5b6168; --rule: #d6d8dc; --accent: #1f4e3d;
  --note-bg: #f6f3ea; --note-rule: #c9b98a; --table-head: #f1f2f4;
}
html { font-size: 10.5pt; }
body {
  font-family: "Bitstream Charter", "Charter", "Liberation Serif", "DejaVu Serif", serif;
  color: var(--ink); line-height: 1.42; margin: 0;
  text-align: justify; hyphens: auto; -webkit-hyphens: auto;
  font-variant-numeric: oldstyle-nums proportional-nums;
}
code, pre {
  font-family: "DejaVu Sans Mono", "Liberation Mono", monospace;
  font-size: 0.86em; font-variant-numeric: normal;
}
code { background: #f3f4f6; padding: 0 .18em; border-radius: 2px; hyphens: none; }
a { color: inherit; text-decoration: none; }

/* Title block */
header.title { margin: 0 0 9mm; text-align: left; }
header.title h1 {
  font-family: "Liberation Sans", "DejaVu Sans", sans-serif;
  font-size: 22pt; line-height: 1.15; letter-spacing: -0.01em;
  margin: 0 0 3mm; font-weight: 700;
}
header.title .subtitle {
  font-size: 12.5pt; color: var(--muted); margin: 0 0 6mm; line-height: 1.3;
  font-family: "Liberation Sans", "DejaVu Sans", sans-serif; font-weight: 400;
}
header.title .meta { font-size: 10pt; color: var(--muted); margin: 0; }
header.title .meta span + span::before { content: "  ·  "; }
header.title::after {
  content: ""; display: block; height: 1px; background: var(--rule); margin-top: 6mm;
}

/* Headings */
h2, h3 {
  font-family: "Liberation Sans", "DejaVu Sans", sans-serif;
  break-after: avoid; page-break-after: avoid; text-align: left;
}
h2 { font-size: 13.5pt; margin: 8mm 0 2.5mm; font-weight: 700; }
h3 { font-size: 11pt; margin: 5mm 0 1.5mm; font-weight: 700; }
h2#abstract { margin-top: 0; }
h2 + p, h3 + p { margin-top: 0; }
p { margin: 0 0 2.4mm; orphans: 3; widows: 3; }
section.abstract { margin: 0 8mm 0 8mm; }
section.abstract h2 { font-size: 11.5pt; text-align: center; margin-bottom: 2mm; }
section.abstract p { font-size: 10pt; }
strong { font-weight: 700; }

/* Lists */
ul, ol { margin: 0 0 2.4mm; padding-left: 5.5mm; }
li { margin: 0 0 1mm; }
li > ul, li > ol { margin-top: 1mm; }
ol ol { list-style: lower-alpha; }

/* Note box */
blockquote.note {
  margin: 3mm 0 4mm; padding: 2.6mm 3.5mm; font-size: 9.5pt;
  background: var(--note-bg); border-left: 2.5pt solid var(--note-rule);
  text-align: left; hyphens: none; break-inside: avoid;
}
blockquote.note p { margin: 0; }

/* Figures */
figure {
  margin: 4mm 0 5mm; break-inside: avoid; page-break-inside: avoid; text-align: center;
}
figure img {
  max-width: 100%; height: auto; border: 1px solid var(--rule);
  box-sizing: border-box; display: inline-block; vertical-align: top;
}
figure.one img { width: 64%; }
figure.tall img { width: 42%; }
figure.pair img { width: 40%; }
figure.pair img + img { margin-left: 3%; }
figure.phone img { width: 62%; }
figure.phone img + img { width: 20%; margin-left: 3%; }
figcaption {
  font-size: 9pt; color: var(--muted); margin-top: 2mm; text-align: center; hyphens: none;
}
figcaption b, p.tcap b { color: var(--ink); }

/* Tables */
p.tcap {
  font-size: 9pt; color: var(--muted); margin: 3.5mm 0 1.2mm; text-align: left;
  break-after: avoid; page-break-after: avoid; hyphens: none;
}
table {
  border-collapse: collapse; width: 100%; font-size: 9.3pt; margin: 0 0 4mm;
  text-align: left; hyphens: none; break-inside: avoid; page-break-inside: avoid;
}
thead th {
  font-family: "Liberation Sans", "DejaVu Sans", sans-serif; font-size: 8.6pt;
  font-weight: 700; background: var(--table-head);
  border-top: 1.2pt solid var(--ink); border-bottom: 0.6pt solid var(--ink);
  padding: 1.4mm 2mm; vertical-align: bottom;
}
tbody td { padding: 1.3mm 2mm; border-bottom: 0.4pt solid var(--rule); vertical-align: top; }
tbody tr:last-child td { border-bottom: 1.2pt solid var(--ink); }
tr { break-inside: avoid; page-break-inside: avoid; }
td:first-child, th:first-child { padding-left: 0; }

/* References */
h2#references + ol { font-size: 9.3pt; padding-left: 7mm; }
h2#references + ol li { margin-bottom: 1.3mm; text-align: left; }
"""

HTML = """<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{title}</title>
<style>{css}</style>
</head>
<body>
<header class="title">
  <h1>{title}</h1>
  <p class="subtitle">{subtitle}</p>
  <p class="meta"><span>{author}</span><span>{date}</span><span>{version}</span></p>
</header>
{body}
</body>
</html>
"""


def front_matter(text: str):
    m = re.match(r"^---\n(.*?)\n---\n", text, re.S)
    meta = {}
    if m:
        for line in m.group(1).splitlines():
            k, _, v = line.partition(":")
            meta[k.strip()] = v.strip().strip('"')
        text = text[m.end():]
    return meta, text


def figures(html: str) -> str:
    n = 0

    def repl(m):
        nonlocal n
        n += 1
        src, alt, title = crop(m.group("src")), m.group("alt"), m.group("title")
        title = crop(title) if title else None
        imgs = f'<img src="{src}" alt="">'
        im = Image.open(HERE / src)
        cls = "tall" if im.height > im.width else "one"
        if title:
            imgs += f'<img src="{title}" alt="">'
            cls = "phone" if "phone" in title else "pair"
        return (f'<figure class="{cls}">{imgs}'
                f'<figcaption><b>Figure {n}.</b> {alt}</figcaption></figure>')

    pat = re.compile(
        r'<p><img alt="(?P<alt>[^"]*)" src="(?P<src>[^"]+)"(?: title="(?P<title>[^"]+)")?\s*/?></p>')
    return pat.sub(repl, html)


def tables(html: str) -> str:
    return re.sub(r"<p><em>(Table \d+\.)(.*?)</em></p>",
                  r'<p class="tcap"><b>\1</b>\2</p>', html)


def main():
    meta, body_md = front_matter(SRC.read_text())
    md = markdown.Markdown(extensions=["tables", "smarty", "sane_lists", "toc"],
                           extension_configs={"toc": {"toc_depth": "2-3"}})
    body = md.convert(body_md)
    body = figures(body)
    body = tables(body)
    body = body.replace("<blockquote>", '<blockquote class="note">')
    # The abstract sits in its own block (narrower, centred heading).
    body = re.sub(r'(<h2 id="abstract">.*?)(?=<h2 )',
                  r'<section class="abstract">\1</section>', body, count=1, flags=re.S)
    OUT.write_text(HTML.format(css=CSS, body=body, **meta))
    print(OUT)


if __name__ == "__main__":
    sys.exit(main())
