from pathlib import Path
import tempfile
import unittest

from check_site import check_site


class CheckSiteTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.html = """<!doctype html><html lang="en"><head>
<title>Agent monitoring</title>
<meta name="description" content="Monitor your agents">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="canonical" href="https://copilot-model-bridge.lohmann.io/">
<meta property="og:title" content="Agent monitoring">
<meta property="og:description" content="Monitor your agents">
<meta property="og:url" content="https://copilot-model-bridge.lohmann.io/">
<meta property="og:image" content="https://copilot-model-bridge.lohmann.io/image.png">
</head><body><h1 id="main">Agent monitoring</h1>
<a href="#main">Overview</a><img src="image.png" alt="Agent status">
<picture><source media="(prefers-color-scheme: dark)" srcset="shot-dark.png">
<img src="shot-light.png" alt="Request activity"></picture>
<p>Latest version: <span id="latest-version">v1.0.0</span></p>
<script>fetch("https://api.github.com/repos/olohmann/copilot-model-bridge/releases/latest")
.then((r) => r.json()).then((release) => {
document.getElementById("latest-version").textContent = release.tag_name; });</script>
</body></html>"""
        for image in ("image.png", "shot-light.png", "shot-dark.png"):
            (self.root / image).touch()
        (self.root / "CNAME").write_text("copilot-model-bridge.lohmann.io\n", encoding="utf-8")
        (self.root / "sitemap.xml").write_text(
            '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">'
            "<url><loc>https://copilot-model-bridge.lohmann.io/</loc></url></urlset>",
            encoding="utf-8",
        )
        (self.root / "robots.txt").write_text(
            "User-agent: *\nAllow: /\n"
            "Sitemap: https://copilot-model-bridge.lohmann.io/sitemap.xml\n",
            encoding="utf-8",
        )

    def validate(self):
        (self.root / "index.html").write_text(self.html, encoding="utf-8")
        return check_site(self.root)

    def test_valid_site(self):
        self.assertEqual(self.validate(), [])

    def test_missing_dark_mode_image(self):
        self.html = self.html.replace(
            '<img src="image.png"',
            '<source srcset="missing-dark.png"><img src="image.png"',
        )
        self.assertIn("missing local resource: missing-dark.png", self.validate())

    def test_missing_fragment(self):
        self.html = self.html.replace('href="#main"', 'href="#install"')
        self.assertIn("missing fragment target: #install", self.validate())

    def test_encoded_path_cannot_escape_site(self):
        self.html = self.html.replace('src="image.png"', 'src="%2e%2e/image.png"')
        self.assertIn(
            "resource escapes the staged site: %2e%2e/image.png", self.validate()
        )

    def test_noindex_is_rejected(self):
        self.html = self.html.replace(
            "</head>", '<meta name="robots" content="FOLLOW, NOINDEX"></head>'
        )
        self.assertIn("robots blocks indexing or link discovery", self.validate())

    def test_sitemap_cannot_use_default_pages_host(self):
        sitemap = self.root / "sitemap.xml"
        sitemap.write_text(
            sitemap.read_text(encoding="utf-8").replace(
                "https://copilot-model-bridge.lohmann.io/",
                "https://olohmann.github.io/copilot-model-bridge/",
            ),
            encoding="utf-8",
        )
        self.assertIn(
            "sitemap must contain only the canonical landing-page URL", self.validate()
        )

    def test_robots_cannot_block_crawling(self):
        robots = self.root / "robots.txt"
        with robots.open("a", encoding="utf-8") as output:
            output.write("Disallow: /\n")
        self.assertIn(
            "robots.txt must allow crawling of the public site", self.validate()
        )

    def test_cname_must_match_domain(self):
        (self.root / "CNAME").write_text("olohmann.github.io\n", encoding="utf-8")
        self.assertIn(
            "CNAME must contain exactly copilot-model-bridge.lohmann.io", self.validate()
        )

    def test_missing_cname(self):
        (self.root / "CNAME").unlink()
        self.assertIn(
            "CNAME must contain exactly copilot-model-bridge.lohmann.io", self.validate()
        )

    def test_picture_needs_dark_counterpart(self):
        self.html = self.html.replace('srcset="shot-dark.png"', 'srcset="image.png"')
        self.assertIn(
            "picture is missing its dark counterpart: shot-light.png", self.validate()
        )

    def test_external_script_is_rejected(self):
        self.html = self.html.replace(
            "</body>", '<script src="https://cdn.example.com/x.js"></script></body>'
        )
        self.assertIn(
            "external scripts are not allowed: https://cdn.example.com/x.js",
            self.validate(),
        )

    def test_unrelated_inline_script_is_rejected(self):
        self.html = self.html.replace(
            "</body>", '<script>fetch("https://tracker.example.com/");</script></body>'
        )
        self.assertIn(
            "inline scripts are only allowed for the latest-version badge",
            self.validate(),
        )


if __name__ == "__main__":
    unittest.main()
