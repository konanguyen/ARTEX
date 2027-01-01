"""harvest_static.py verifies TLS certificates and host names; --cafile trusts a lab CA or self-signed certificate;
no switch turns verification off; an unusable --cafile fails closed (#992). Loopback HTTPS, throwaway PKI, no network.

Run: python3 -m unittest skills/api-recon/scripts/test_harvest_tls.py
"""
import contextlib
import importlib.util
import io
import os
import ssl
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest import mock

from test_spider_tls import make_pki

HERE = os.path.dirname(os.path.abspath(__file__))


def load():
    spec = importlib.util.spec_from_file_location("harvest_static_under_test", os.environ.get("HARVEST_STATIC") or os.path.join(HERE, "harvest_static.py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class H(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls._pki = tempfile.TemporaryDirectory()
        cls.pki = cls._pki.name
        make_pki(cls.pki)

    @classmethod
    def tearDownClass(cls):
        cls._pki.cleanup()

    def serve(self, leaf):
        hits = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                hits.append(self.path)
                body = b"<html><script src='/a.js'></script></html>"
                self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers()
                self.wfile.write(body)

            def log_message(self, *a):
                pass

        srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        ctx = ssl.create_default_context(ssl.Purpose.CLIENT_AUTH)
        ctx.minimum_version = ssl.TLSVersion.TLSv1_2
        ctx.load_cert_chain(os.path.join(self.pki, leaf + ".pem"), os.path.join(self.pki, leaf + ".key"))
        srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
        t = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
        t.start()
        self.addCleanup(srv.server_close)
        self.addCleanup(t.join, 5)
        self.addCleanup(srv.shutdown)
        return f"https://127.0.0.1:{srv.server_port}", hits

    def run_main(self, base, *extra):
        out = tempfile.TemporaryDirectory()
        self.addCleanup(out.cleanup)
        env = {"SSL_CERT_FILE": os.path.join(self.pki, "none.pem"), "SSL_CERT_DIR": os.path.join(self.pki, "nodir")}
        err = io.StringIO()
        code = 0
        with mock.patch.dict(os.environ, env), mock.patch.object(sys, "argv", ["harvest_static.py", base, out.name, *extra]), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
            try:
                load().main()
            except SystemExit as e:
                code = e.code
        return code, err.getvalue()

    def test_untrusted_certificate_is_refused(self):
        base, hits = self.serve("good")
        self.run_main(base)
        self.assertEqual(hits, [], "request sent over an unverified connection")

    def test_cafile_accepts_the_lab_ca(self):
        base, hits = self.serve("good")
        self.run_main(base, "--cafile", os.path.join(self.pki, "ca.pem"))
        self.assertIn("/", hits)

    def test_cafile_keeps_the_host_name_check(self):
        base, hits = self.serve("wrong")
        self.run_main(base, "--cafile", os.path.join(self.pki, "ca.pem"))
        self.assertEqual(hits, [])

    def test_invalid_cafile_fails_closed(self):
        base, hits = self.serve("good")
        bad = os.path.join(self.pki, "garbage.pem")
        open(bad, "w").write("not a certificate")
        for path in (bad, os.path.join(self.pki, "missing.pem")):
            code, err = self.run_main(base, "--cafile", path)
            self.assertEqual(code, 2)
            self.assertIn("cannot load certificates", err)
        self.assertEqual(hits, [])

    def test_no_verification_bypass_in_source(self):
        src = open(os.path.join(HERE, "harvest_static.py")).read()
        self.assertNotIn("CERT_NONE", src)
        self.assertNotIn("check_hostname = False", src)
        ctx = load().tls_context()
        self.assertEqual(ctx.verify_mode, ssl.CERT_REQUIRED)
        self.assertTrue(ctx.check_hostname)


if __name__ == "__main__":
    unittest.main()
