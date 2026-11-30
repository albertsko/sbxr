"""Check Markdown classification without booting a VM or substituting commands."""

from pathlib import Path
import unittest

from run import parse, REQUIRED


class FenceTests(unittest.TestCase):
    doc = (Path(__file__).resolve().parents[2] / "docs/quickstart.md").read_text()

    def test_exact_body(self):
        steps = parse(self.doc)
        self.assertEqual(list(steps), list(REQUIRED))
        for body in steps.values():
            self.assertIn(f"```sh\n{body}```", self.doc)
        self.assertIn('eval "$(sbxr env dev)"\ndocker context show\ndocker run', steps["environment"])

    def test_invalid_selection(self):
        marker = "<!-- quickstart: init foreground -->"
        for doc in ("", self.doc.replace(marker, ""), self.doc.replace(marker, marker + "\n" + marker),
                    self.doc.replace(marker, marker.replace("foreground", "alternative")),
                    self.doc + "\n```sh\ntrue\n```\n", self.doc.replace("sbxr init --yes\n", "")):
            with self.subTest(), self.assertRaises(ValueError):
                parse(doc)

    def test_retry_uses_same_verified_request(self):
        steps = parse(self.doc)
        self.assertEqual(steps["deny"], steps["retry"])
        self.assertIn('--cacert "${CURL_CA:-/run/sbxr/ca-bundle.pem}"', steps["retry"])
        self.assertNotIn("/dev/stdin", self.doc)


if __name__ == "__main__":
    unittest.main()
