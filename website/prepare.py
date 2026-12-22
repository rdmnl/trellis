#!/usr/bin/env python3
"""Builds the docs site's source (website/build/docs) from the repository's
Markdown, so the site never drifts from the README and the guide.

Each page is a file of the repository. A link to another page becomes a link
to that page on the site, an image is copied, and a link to any other file of
the repository points at it on GitHub.

Run from anywhere: python3 website/prepare.py
"""

import os
import re
import shutil

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, "website", "build", "docs")
GITHUB = "https://github.com/rdmnl/trellis"

# Repository file -> page on the site.
PAGES = {
    "README.md": "index.md",
    "scaffold/README.md": "guide.md",
    "archtest/README.md": "archtest.md",
    "archtest/rules.md": "rules.md",
    "CHANGELOG.md": "changelog.md",
}

# Sections of the README that are for contributors, not users: the site links
# to them on GitHub instead.
README_DROP = ("## Development", "## Releasing")

IMAGE = re.compile(r"\.(png|gif|svg|jpe?g|webp)$", re.I)
MD_LINK = re.compile(r"(\]\()([^)\s]+)(\))")
HTML_LINK = re.compile(r"""((?:src|href|srcset)=")([^"]+)(")""")


def target(src, link):
    """Where a link in repository file src should point on the site."""
    if re.match(r"^[a-z][a-z0-9+.-]*:", link, re.I) or link.startswith("#"):
        return link
    path, _, anchor = link.partition("#")
    repo_path = os.path.normpath(os.path.join(os.path.dirname(src), path))
    anchor = "#" + anchor if anchor else ""
    if repo_path in PAGES:
        return PAGES[repo_path] + anchor
    if IMAGE.search(repo_path):
        dest = os.path.join(OUT, "assets", os.path.basename(repo_path))
        os.makedirs(os.path.dirname(dest), exist_ok=True)
        shutil.copyfile(os.path.join(ROOT, repo_path), dest)
        return "assets/" + os.path.basename(repo_path)
    kind = "tree" if os.path.isdir(os.path.join(ROOT, repo_path)) else "blob"
    return f"{GITHUB}/{kind}/main/{repo_path}{anchor}"


def drop_sections(text, headings):
    out, skipping = [], False
    for line in text.splitlines(keepends=True):
        if line.startswith("## "):
            skipping = line.rstrip() in headings
        if not skipping:
            out.append(line)
    return "".join(out)


def main():
    shutil.rmtree(OUT, ignore_errors=True)
    os.makedirs(OUT)
    for src, page in PAGES.items():
        with open(os.path.join(ROOT, src), encoding="utf-8") as f:
            text = f.read()
        if src == "README.md":
            text = drop_sections(text, README_DROP)
            text += (
                "\n## Contributing\n\nSee [`CONTRIBUTING.md`]"
                f"({GITHUB}/blob/main/CONTRIBUTING.md) on GitHub.\n"
            )
        text = MD_LINK.sub(lambda m: m[1] + target(src, m[2]) + m[3], text)
        text = HTML_LINK.sub(lambda m: m[1] + target(src, m[2]) + m[3], text)
        with open(os.path.join(OUT, page), "w", encoding="utf-8") as f:
            f.write(text)
    extra = os.path.join(ROOT, "website", "extra")
    for name in os.listdir(extra):
        shutil.copyfile(os.path.join(extra, name), os.path.join(OUT, name))
    # The mark doubles as the site's logo and favicon.
    shutil.copyfile(
        os.path.join(ROOT, ".github", "assets", "mark.svg"),
        os.path.join(OUT, "assets", "mark.svg"),
    )


if __name__ == "__main__":
    main()
