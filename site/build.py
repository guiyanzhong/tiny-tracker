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
<link rel="canonical" href="{canonical}">
<meta property="og:type" content="website">
<meta property="og:site_name" content="tiny-tracker">
<meta property="og:title" content="tiny-tracker — a ledger-first ticket hub for human-agent teams">
<meta property="og:description" content="Events are the truth, ticket state is a cache. Humans hold the gates, agents do the sweat — one write path, explicit state machine, token-authenticated API.">
<meta property="og:url" content="{canonical}">
<meta property="og:image" content="https://tiny-tracker.dev/assets/og-image.png">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta name="twitter:card" content="summary_large_image">
<meta name="twitter:title" content="tiny-tracker — a ledger-first ticket hub for human-agent teams">
<meta name="twitter:description" content="Events are the truth, ticket state is a cache. Humans hold the gates, agents do the sweat — one write path, explicit state machine, token-authenticated API.">
<meta name="twitter:image" content="https://tiny-tracker.dev/assets/og-image.png">
<link rel="icon" type="image/png" sizes="48x48" href="/favicon-48.png">
<link rel="icon" type="image/png" sizes="192x192" href="/favicon-192.png">
<link rel="icon" type="image/png" sizes="32x32" href="/favicon-32.png">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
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
    html_out = TEMPLATE.format(title=html.escape(title), body=body,
                               canonical=f"https://tiny-tracker.dev/docs/{out_name.removesuffix('.html')}")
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
        body=f"<h1>Documentation</h1><ul>{''.join(index_links)}</ul>",
        canonical="https://tiny-tracker.dev/docs/")
    (SITE / "docs" / "index.html").write_text(idx, encoding="utf-8")
    print("rendered index.html")

if __name__ == "__main__":
    main()
