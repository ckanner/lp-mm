"""Test counterparts of the document store and the scanner. Loopback TLS only.

Both are written without a look at the adapters: the signature is computed again
from the public description of AWS Signature Version 4, and each identity may do
no more than the sample policies in deploy/README.md grant.
"""
from datetime import datetime, timedelta, timezone
import hashlib
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import socketserver
import ssl
import struct
import threading
import time
from urllib.parse import parse_qsl, quote, unquote, urlsplit
from xml.sax.saxutils import escape

REGION = "check-region-1"
WALLET = {("PUT", "quarantine")}
CHECKER = {("GET", "quarantine"), ("DELETE", "quarantine"), ("LIST", "quarantine"),
           ("PUT", "clean"), ("DELETE", "clean"), ("LIST", "clean")}
HARMFUL = b"harmful sample"


def encoded(root):
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_2
    tls.load_cert_chain(root / "crt", root / "key")
    return tls


class Server:
    """Serves in threads while the block runs. A broken connection is no news."""

    daemon_threads = True

    def __enter__(self):
        threading.Thread(target=self.serve_forever, args=(0.05,), daemon=True).start()
        return self

    def __exit__(self, *_):
        self.shutdown()
        self.server_close()

    def get_request(self):
        raw, address = super().get_request()
        raw.settimeout(30)
        # The handshake belongs to the thread of the request.
        return self.tls.wrap_socket(raw, server_side=True, do_handshake_on_connect=False), address

    def handle_error(self, *_):
        pass

    @property
    def port(self):
        return self.server_address[1]


def signature(secret, method, target, headers, signed, digest):
    parts = urlsplit(target)
    query = sorted((quote(k, safe="-_.~"), quote(v, safe="-_.~")) for k, v in parse_qsl(parts.query, keep_blank_values=True))
    canonical = "\n".join([method, quote(unquote(parts.path), safe="/-_.~"), "&".join(f"{k}={v}" for k, v in query),
                           *(f"{name}:{' '.join(headers[name].split())}" for name in signed), "", ";".join(signed), digest])
    at = headers["x-amz-date"]
    scope = f"{at[:8]}/{REGION}/s3/aws4_request"
    key = b"AWS4" + secret.encode()
    for part in scope.split("/"):
        key = hmac.digest(key, part.encode(), "sha256")
    text = "\n".join(["AWS4-HMAC-SHA256", at, scope, hashlib.sha256(canonical.encode()).hexdigest()])
    return scope, hmac.digest(key, text.encode(), "sha256").hex()


class Bucket(Server, ThreadingHTTPServer):
    """One bucket. identities maps an access key to its secret and its grants."""

    def __init__(self, root, identities, *, keep=True):
        self.tls, self.identities, self.keep = encoded(root), identities, keep
        self.objects, self.guard, self.refused = {}, threading.Lock(), []
        super().__init__(("127.0.0.1", 0), BucketHandler)

    def names(self):
        with self.guard:
            return sorted(self.objects)


class BucketHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def reply(self, status, body=b""):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def allowed(self, body):
        headers = {name.lower(): value for name, value in self.headers.items()}
        try:
            scheme, _, rest = headers["authorization"].partition(" ")
            fields = dict(part.strip().split("=", 1) for part in rest.split(","))
            access, scope = fields["Credential"].split("/", 1)
            secret, grants = self.server.identities[access]
            signed, digest = fields["SignedHeaders"].split(";"), headers["x-amz-content-sha256"]
            expected = signature(secret, self.command, self.path, headers, signed, digest)
            at = datetime.strptime(headers["x-amz-date"], "%Y%m%dT%H%M%SZ").replace(tzinfo=timezone.utc)
        except (KeyError, ValueError):
            return False
        parts = urlsplit(self.path)
        query = dict(parse_qsl(parts.query))
        listing = parts.path == "/" and query.get("list-type") == "2"
        area = (query.get("prefix", "") if listing else parts.path.lstrip("/")).split("/")[0]
        return (scheme == "AWS4-HMAC-SHA256" and hmac.compare_digest(expected[1], fields["Signature"]) and expected[0] == scope
                and signed == sorted(signed) and {"host", "x-amz-content-sha256", "x-amz-date"} <= set(signed)
                and digest == hashlib.sha256(body).hexdigest() and abs(datetime.now(timezone.utc) - at) < timedelta(minutes=15)
                and ("LIST" if listing else self.command, area) in grants)

    def answer(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        if not self.allowed(body):
            with self.server.guard:
                self.server.refused.append(f"{self.command} {self.path.split('/')[1][:12]}")
            return self.reply(403)
        parts = urlsplit(self.path)
        name, now = unquote(parts.path)[1:], datetime.now(timezone.utc)
        with self.server.guard:
            objects = self.server.objects
            if self.command == "PUT":
                objects[name] = (body if self.server.keep else b"", now)
            elif self.command == "DELETE":
                objects.pop(name, None)
            elif not name:
                query = dict(parse_qsl(parts.query))
                found = sorted(k for k in objects if k.startswith(query["prefix"]) and k > query.get("start-after", ""))
                rows = "".join(f"<Contents><Key>{escape(k)}</Key><LastModified>{objects[k][1]:%Y-%m-%dT%H:%M:%S.000Z}</LastModified></Contents>"
                               for k in found[:int(query["max-keys"])])
                body = f'<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">{rows}</ListBucketResult>'.encode()
                return self.reply(200, body)
            elif name in objects:
                return self.reply(200, objects[name][0])
            else:
                # Who may list only below a prefix does not learn that an object is
                # missing: a GetObject carries no prefix, so S3 answers 403.
                return self.reply(403)
        return self.reply(204 if self.command == "DELETE" else 200)

    do_GET = do_PUT = do_DELETE = answer


class Scanner(Server, socketserver.ThreadingTCPServer):
    """Speaks as much of the clamd protocol as one question needs."""

    allow_reuse_address = True

    def __init__(self, root):
        self.tls, self.seen = encoded(root), []
        super().__init__(("127.0.0.1", 0), ScannerHandler)


class ScannerHandler(socketserver.StreamRequestHandler):
    def handle(self):
        command = b""
        while not command.endswith(b"\0"):
            part = self.rfile.read(1)
            if not part:
                return
            command += part
        if command == b"zVERSION\0":
            self.wfile.write(f"ClamAV 1.4.3/27500/{time.asctime(time.gmtime())}\0".encode())
        elif command == b"zINSTREAM\0":
            text = b""
            while size := struct.unpack("!I", self.rfile.read(4))[0]:
                text += self.rfile.read(size)
            self.server.seen.append(text)
            self.wfile.write(b"stream: Check.Sample FOUND\0" if HARMFUL in text else b"stream: OK\0")
