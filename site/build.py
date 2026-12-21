"""Render ../docs/*.md + README quickstart into docs/*.html using template.html.
A maintainer tool, not a build chain: run it when docs change, commit the output.
Usage: python3 site/build.py   (needs: pip install markdown)
"""
import html
import pathlib

import markdown as mdlib

SITE = pathlib.Path(__file__).parent
ROOT = SITE.parent

TEMPLATE = """<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{title} — tiny-tracker docs</title>
<link rel="stylesheet" href="../style.css">
</head><body class="docpage">
<nav class="topnav"><a href="../index.html" class="brand">tiny-tracker</a>
<span class="navlinks"><a href="../index.html">home</a><a href="index.html">docs</a>
<a href="https://github.com/guiyanzhong/tiny-tracker">github</a></span></nav>
<main class="doc">{body}</main>
<footer>tiny-tracker — ledger-first ticket hub · Apache-2.0 licensed</footer>
</body></html>"""

def render(md_path: pathlib.Path, out_name: str, title: str):
    text = md_path.read_text(encoding="utf-8")
    body = mdlib.markdown(text, extensions=["fenced_code", "tables"])
    html_out = TEMPLATE.format(title=html.escape(title), body=body)
    (SITE / "docs" / out_name).write_text(html_out, encoding="utf-8")
    print(f"rendered {out_name}")

def main():
    index_links = []
    for md in sorted(ROOT.glob("docs/*.md")):
        out = md.stem + ".html"
        render(md, out, md.stem)
        index_links.append(f'<li><a href="{out}">{html.escape(md.stem)}</a></li>')
    idx = TEMPLATE.format(
        title="index",
        body=f"<h1>Documentation</h1><ul>{''.join(index_links)}</ul>")
    (SITE / "docs" / "index.html").write_text(idx, encoding="utf-8")
    print("rendered index.html")

if __name__ == "__main__":
    main()
