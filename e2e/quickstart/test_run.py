"""Check Markdown classification without booting a VM or substituting commands."""

from pathlib import Path
import socket
from tempfile import TemporaryDirectory
import unittest

from subprocess import CompletedProcess
from run import denial_summary, link_systemd_socket, parse, REQUIRED, wait_launchd


class FenceTests(unittest.TestCase):
    doc = (Path(__file__).resolve().parents[2] / "docs/quickstart.md").read_text()

    def test_exact_body(self):
        steps = parse(self.doc)
        self.assertEqual(list(steps), list(REQUIRED))
        for body in steps.values():
            self.assertIn(f"```sh\n{body}```", self.doc)
        self.assertIn('eval "$(sbxr env dev)"\ndocker context show\ndocker run', steps["environment"])

    def test_credential_uses_single_brace_marker(self):
        credential = parse(self.doc)["credential"]
        self.assertIn("--template 'Bearer {secret}'", credential)
        self.assertNotIn("{{secret}}", credential)

    def test_denial_summary_allowlists_fields(self):
        domain = "https.e2e.sbxr.test"
        records = [
            {"id": 1, "name": domain + ".", "reason": "default_deny", "name_source": "dns", "dst": "10.0.0.1:443"},
            {"id": 2, "name": domain + ".localdomain", "reason": "default_deny", "name_source": "dns"},
            {"id": 3, "name": "private.example", "reason": "default_deny", "name_source": "dns",
             "dst": "192.0.2.7:443", "token": "do-not-copy"},
        ]
        lines = [denial_summary(r, domain) for r in records]
        self.assertIn("name=domain ", lines[0])
        self.assertIn("name=domain+suffix ", lines[1])
        self.assertIn("name=other-name ", lines[2])
        for text in ("private.example", "192.0.2.7", "do-not-copy", "10.0.0.1"):
            self.assertNotIn(text, "\n".join(lines))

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

    def test_launchd_readiness(self):
        def result(state, path):
            return CompletedProcess([], 0, f"program = {path}\nstate = {state}\n", "")

        states = iter([result("spawn scheduled", "/fixture/sbxr"), result("running", "/fixture/sbxr")])
        wait_launchd(lambda: next(states), "/fixture/sbxr")
        with self.assertRaisesRegex(ValueError, "unexpected daemon executable"):
            wait_launchd(lambda: result("running", "/other/sbxr"), "/fixture/sbxr")
        with self.assertRaisesRegex(ValueError, "deadline"):
            wait_launchd(lambda: result("waiting", "/fixture/sbxr"), "/fixture/sbxr", timeout=0)


class SystemdSocketTests(unittest.TestCase):
    def test_only_manager_socket_is_shared(self):
        with TemporaryDirectory() as tmp, socket.socket(socket.AF_UNIX) as server:
            native, private = Path(tmp) / "n", Path(tmp) / "r"
            (native / "systemd").mkdir(parents=True)
            private.mkdir()
            server.bind(str(native / "systemd/private"))
            server.listen()
            link = link_systemd_socket(private, native)
            with socket.socket(socket.AF_UNIX) as client:
                client.connect(str(private / "systemd/private"))
            (private / "sbxr").mkdir()
            self.assertFalse((native / "sbxr").exists())
            link.unlink()
            self.assertTrue((native / "systemd/private").is_socket())


if __name__ == "__main__":
    unittest.main()
