#!/usr/bin/env python3
import argparse
from html.parser import HTMLParser
from pathlib import Path
import re
import sys
from urllib.parse import unquote, urljoin, urlsplit
import xml.etree.ElementTree as ET


SITE_URL = "https://copilot-model-bridge.lohmann.io/"
SITE_DOMAIN = urlsplit(SITE_URL).netloc
RELEASES_API = "https://api.github.com/repos/olohmann/copilot-model-bridge/releases/latest"
VERSION_BADGE_ID = "latest-version"
DARK_MEDIA = "(prefers-color-scheme: dark)"


class SiteHTML(HTMLParser):
    def __init__(self):
        super().__init__()
        self.meta = {}
        self.canonicals = []
        self.references = []
        self.ids = set()
        self.errors = []
        self.h1_count = 0
        self.in_title = False
        self.title = ""
        self.language = ""
        self.scripts = []
        self.in_script = False
        self.dark_sources = None

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "html":
            self.language = attrs.get("lang", "")
        if tag == "title":
            self.in_title = True
        if tag == "script":
            if attrs.get("src") is not None:
                self.errors.append(f"external scripts are not allowed: {attrs['src']}")
            self.in_script = True
            self.scripts.append("")
        if tag == "picture":
            self.dark_sources = set()
        if tag == "source" and self.dark_sources is not None:
            if attrs.get("media", "").replace(" ", "") == DARK_MEDIA.replace(" ", ""):
                self.dark_sources.add(attrs.get("srcset", "").strip())
        if tag == "img" and self.dark_sources is not None:
            source = attrs.get("src", "")
            dark = re.sub(r"-light(\.\w+)$", r"-dark\1", source)
            if dark == source:
                self.errors.append(f"picture image must be a -light variant: {source}")
            elif dark not in self.dark_sources:
                self.errors.append(f"picture is missing its dark counterpart: {source}")
        if tag == "h1":
            self.h1_count += 1
        if identifier := attrs.get("id"):
            if identifier in self.ids:
                self.errors.append(f"duplicate id: {identifier}")
            self.ids.add(identifier)
        if tag == "meta":
            key = attrs.get("name") or attrs.get("property")
            if key:
                self.meta.setdefault(key.lower(), []).append(attrs.get("content", ""))
            if attrs.get("http-equiv", "").lower() == "refresh":
                self.errors.append("the landing page must not use a meta refresh redirect")
        if tag == "link" and "canonical" in attrs.get("rel", "").split():
            self.canonicals.append(attrs.get("href", ""))
        if tag == "img" and not attrs.get("alt", "").strip():
            self.errors.append(f"image needs descriptive alt text: {attrs.get('src', '')}")
        for attribute in ("href", "src"):
            if attribute in attrs:
                self.references.append(attrs[attribute])
        if "srcset" in attrs:
            for candidate in attrs["srcset"].split(","):
                parts = candidate.split()
                if parts:
                    self.references.append(parts[0])

    def handle_endtag(self, tag):
        if tag == "title":
            self.in_title = False
        if tag == "script":
            self.in_script = False
        if tag == "picture":
            self.dark_sources = None

    def handle_data(self, data):
        if self.in_title:
            self.title += data
        if self.in_script:
            self.scripts[-1] += data


def check_scripts(page: SiteHTML) -> list[str]:
    """Allow only the inline script that updates the latest-version badge."""
    inline = [script for script in page.scripts if script.strip()]
    if not inline:
        return []
    urls = set(re.findall(r"https?://[^\s\"'`)]+", "".join(inline)))
    if (
        len(inline) > 1
        or urls != {RELEASES_API}
        or VERSION_BADGE_ID not in inline[0]
        or VERSION_BADGE_ID not in page.ids
    ):
        return ["inline scripts are only allowed for the latest-version badge"]
    return []


def check_site(root: Path) -> list[str]:
    root = root.resolve()
    page = SiteHTML()
    page.feed((root / "index.html").read_text(encoding="utf-8"))
    errors = page.errors + check_scripts(page)
    cname = root / "CNAME"
    if not cname.is_file() or cname.read_text(encoding="utf-8").strip() != SITE_DOMAIN:
        errors.append(f"CNAME must contain exactly {SITE_DOMAIN}")
    if not page.title.strip() or page.h1_count != 1 or page.language != "en":
        errors.append("the page needs a title, exactly one H1, and lang=en")
    if page.canonicals != [SITE_URL]:
        errors.append(f"expected one canonical URL: {SITE_URL}")
    for key in ("description", "viewport", "og:title", "og:description", "og:image"):
        values = page.meta.get(key, [])
        if len(values) != 1 or not values[0].strip():
            errors.append(f"expected one nonempty {key} meta tag")
    if page.meta.get("og:url") != [SITE_URL]:
        errors.append("og:url must match the canonical URL")
    for key in ("robots", "googlebot", "bingbot"):
        for value in page.meta.get(key, []):
            directives = {part.strip().lower() for part in value.split(",")}
            if directives & {"noindex", "nofollow", "none"}:
                errors.append(f"{key} blocks indexing or link discovery")

    references = page.references + page.meta.get("og:image", [])
    for reference in references:
        if not reference.strip():
            errors.append("empty resource or link URL")
            continue
        target = urlsplit(urljoin(SITE_URL, reference))
        if target.scheme not in ("https", "mailto"):
            errors.append(f"unexpected URL scheme: {reference}")
            continue
        if target.netloc != urlsplit(SITE_URL).netloc:
            continue
        path = unquote(target.path).lstrip("/")
        resource = (root / (path or "index.html")).resolve()
        if not resource.is_relative_to(root):
            errors.append(f"resource escapes the staged site: {reference}")
        elif not resource.is_file():
            errors.append(f"missing local resource: {reference}")
        elif resource == root / "index.html" and target.fragment not in page.ids | {""}:
            errors.append(f"missing fragment target: {reference}")

    sitemap = ET.parse(root / "sitemap.xml")
    urls = [
        element.text
        for element in sitemap.findall("{http://www.sitemaps.org/schemas/sitemap/0.9}url/"
                                       "{http://www.sitemaps.org/schemas/sitemap/0.9}loc")
    ]
    if urls != [SITE_URL]:
        errors.append("sitemap must contain only the canonical landing-page URL")
    robots = (root / "robots.txt").read_text(encoding="utf-8")
    directives = []
    for line in robots.splitlines():
        line = line.partition("#")[0].strip()
        if line:
            key, separator, value = line.partition(":")
            if not separator:
                errors.append(f"invalid robots.txt directive: {line}")
            directives.append((key.lower(), value.strip()))
    if ("sitemap", SITE_URL + "sitemap.xml") not in directives:
        errors.append("robots.txt must advertise the canonical sitemap")
    if ("user-agent", "*") not in directives or any(
        key == "disallow" and value for key, value in directives
    ):
        errors.append("robots.txt must allow crawling of the public site")
    return errors


def main() -> int:
    parser = argparse.ArgumentParser(description="Validate a staged Copilot Model Bridge website.")
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        errors = check_site(args.directory)
    except (OSError, UnicodeError, ET.ParseError, ValueError) as error:
        print(f"error: cannot validate website: {error}", file=sys.stderr)
        return 1
    for error in errors:
        print(f"error: {error}", file=sys.stderr)
    if errors:
        return 1
    print("Website metadata, crawlability, and local links are valid.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
