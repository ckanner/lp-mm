"""Read one PostgreSQL snapshot for the private OTel collector."""
from http.server import HTTPServer
import subprocess

import metrics


class CollectorOnly(metrics.Handler):
    def do_GET(self):
        if self.client_address[0] != "172.28.23.10" or self.path != "/metrics":
            self.send_error(404)
            return
        prefix = "# TYPE lpmm_database_up gauge\nlpmm_database_up "
        try:
            result = subprocess.run(
                ["/usr/bin/psql", "-XwqAt", "-v", "ON_ERROR_STOP=1", "-h", "/srv/lpmm",
                 "-p", "59871", "-U", "lpmm_app", "-d", "postgres", "-v", "installation=/srv/lpmm"],
                input=metrics.QUERY, timeout=3, check=True, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL)
            data = "1\n" + "\n".join(metrics.lines(result.stdout)) + "\n"
        except (ValueError, OSError, subprocess.SubprocessError):
            data = "0\n"
        body = (prefix + data).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    with HTTPServer(("172.28.23.1", 9464), CollectorOnly) as http:
        http.serve_forever()
