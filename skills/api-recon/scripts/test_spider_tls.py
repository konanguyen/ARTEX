"""spider_mpa.py verifies TLS certificates and host names by default, so the --cookie session is never sent over a
connection an on-path party could terminate. There is no switch that turns verification off; --cafile trusts a lab CA or
self-signed certificate in addition, with the host name still checked (#992).
Loopback HTTPS servers with a throwaway CA made by the openssl CLI at test time; synthetic data only.

Run: python3 -m unittest skills/api-recon/scripts/test_spider_tls.py
(SPIDER_MPA=<path> tests another copy of the script.)
"""
import contextlib
import importlib.util
import io
import os
import pathlib
import ssl
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = pathlib.Path(os.environ.get("SPIDER_MPA") or HERE / "spider_mpa.py")
COOKIE = "session=synthetic-test-cookie"


def load():
    spec = importlib.util.spec_from_file_location("spider_mpa_under_test", SCRIPT)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class Recorder:
    def __init__(self):
        self.lock = threading.Lock()
        self.calls = []

    def add(self, path, cookie):
        with self.lock:
            self.calls.append((path, cookie))

    def snapshot(self):
        with self.lock:
            return list(self.calls)


def make_handler(rec, routes):
    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            rec.add(self.path, self.headers.get("Cookie"))
            status, headers, body = routes(self.path)
            self.send_response(status)
            for k, v in headers:
                self.send_header(k, v)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass

    return Handler


def html(*hrefs):
    return 200, [("Content-Type", "text/html")], ("<p>page</p>" + "".join(f'<a href="{h}">x</a>' for h in hrefs)).encode()


def openssl(*args, cwd):
    subprocess.run(["openssl", *args], cwd=cwd, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def make_pki(d):
    """A CA and two leaf certificates signed by it: one for IP 127.0.0.1, one for another name only."""
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "ca.key", "-out", "ca.pem", "-days", "2",
            "-subj", "/CN=spider-test-ca", "-addext", "basicConstraints=critical,CA:TRUE",
            "-addext", "keyUsage=critical,keyCertSign,cRLSign", cwd=d)
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "self.key", "-out", "self.pem", "-days", "2",
            "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", cwd=d)
    for name, san in (("good", "IP:127.0.0.1"), ("wrong", "DNS:other.test")):
        with open(os.path.join(d, name + ".ext"), "w") as fh:
            fh.write(f"subjectAltName={san}\nbasicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
                     "extendedKeyUsage=serverAuth\nauthorityKeyIdentifier=keyid\nsubjectKeyIdentifier=hash\n")
        openssl("req", "-newkey", "rsa:2048", "-nodes", "-keyout", name + ".key", "-out", name + ".csr",
                "-subj", "/CN=" + name, cwd=d)
        openssl("x509", "-req", "-in", name + ".csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial",
                "-out", name + ".pem", "-days", "2", "-extfile", name + ".ext", cwd=d)


class TLS(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls._pki = tempfile.TemporaryDirectory()
        cls.pki = cls._pki.name
        make_pki(cls.pki)

    @classmethod
    def tearDownClass(cls):
        cls._pki.cleanup()

    def serve(self, leaf):
        rec = Recorder()
        srv = ThreadingHTTPServer(("127.0.0.1", 0), make_handler(rec, lambda p: html("/page") if p == "/" else html()))
        # secure defaults (no TLSv1/TLSv1.1), never a bare SSLContext(PROTOCOL_TLS_SERVER)
        ctx = ssl.create_default_context(ssl.Purpose.CLIENT_AUTH)
        ctx.minimum_version = ssl.TLSVersion.TLSv1_2
        ctx.load_cert_chain(os.path.join(self.pki, leaf + ".pem"), os.path.join(self.pki, leaf + ".key"))
        srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
        t = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
        t.start()
        self.addCleanup(srv.server_close)
        self.addCleanup(t.join, 5)
        self.addCleanup(srv.shutdown)
        return f"https://127.0.0.1:{srv.server_port}", rec

    def crawl(self, base, *extra, trust_ca=False):
        out = tempfile.TemporaryDirectory()
        self.addCleanup(out.cleanup)
        env = {"SSL_CERT_FILE": os.path.join(self.pki, "ca.pem") if trust_ca else os.path.join(self.pki, "none.pem"),
               "SSL_CERT_DIR": os.path.join(self.pki, "nodir")}
        argv = ["spider_mpa.py", base, out.name, "--cookie", COOKIE, "--delay", "0", "--max", "5", *extra]
        err = io.StringIO()
        with mock.patch.dict(os.environ, env), mock.patch.object(sys, "argv", argv), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
            load().main()
        return err.getvalue()

    def test_untrusted_certificate_gets_no_request_and_no_cookie(self):
        base, rec = self.serve("good")  # signed by a CA the client does not trust
        err = self.crawl(base)
        self.assertEqual(rec.snapshot(), [], "a request (with the session cookie) went over an unverified connection")
        self.assertIn("not verified", err)
        self.assertIn("--cafile", err)

    def test_host_name_mismatch_gets_no_request(self):
        base, rec = self.serve("wrong")  # trusted CA, certificate for another name
        self.crawl(base, trust_ca=True)
        self.assertEqual(rec.snapshot(), [], "a certificate for another host name was accepted")

    def test_verified_certificate_crawls_with_cookie(self):
        base, rec = self.serve("good")
        err = self.crawl(base, trust_ca=True)
        calls = rec.snapshot()
        self.assertIn("/", [p for p, _ in calls])
        self.assertIn("/page", [p for p, _ in calls])
        self.assertTrue(all(c == COOKIE for _, c in calls), calls)
        self.assertNotIn("not verified", err)

    def test_cafile_trusts_a_lab_ca_and_a_self_signed_certificate(self):
        for leaf, cafile in (("good", "ca.pem"), ("self", "self.pem")):
            with self.subTest(leaf=leaf):
                base, rec = self.serve(leaf)
                self.crawl(base, "--cafile", os.path.join(self.pki, cafile))
                calls = rec.snapshot()
                self.assertIn("/", [p for p, _ in calls])
                self.assertTrue(all(c == COOKIE for _, c in calls), calls)

    def test_cafile_keeps_the_host_name_check(self):
        base, rec = self.serve("wrong")
        self.crawl(base, "--cafile", os.path.join(self.pki, "ca.pem"))
        self.assertEqual(rec.snapshot(), [], "--cafile turned the host-name check off")

    def test_no_switch_turns_verification_off(self):
        base, rec = self.serve("good")
        for flag in ("--insecure", "-k", "--no-verify"):
            with self.subTest(flag=flag), self.assertRaises(SystemExit):
                self.crawl(base, flag)
        self.assertEqual(rec.snapshot(), [])

    def test_unreadable_cafile_is_refused(self):
        with self.assertRaises(SystemExit):
            self.crawl("https://127.0.0.1:1", "--cafile", os.path.join(self.pki, "missing.pem"))

    def test_context_table(self):
        mod = load()
        for cafile in (None, os.path.join(self.pki, "ca.pem")):
            with self.subTest(cafile=cafile):
                ctx = mod.tls_context(cafile)
                self.assertEqual(ctx.verify_mode, ssl.CERT_REQUIRED)
                self.assertTrue(ctx.check_hostname)
        self.assertNotIn("CERT_NONE", mod.__loader__.get_source(mod.__name__) or "")
        # the module-level opener (used before main parses the flags) verifies
        https = [h for h in mod.OPENER.handlers if isinstance(h, mod.urllib.request.HTTPSHandler)]
        self.assertEqual(len(https), 1)
        self.assertEqual(https[0]._context.verify_mode, ssl.CERT_REQUIRED)
        self.assertTrue(https[0]._context.check_hostname)


if __name__ == "__main__":
    unittest.main()
