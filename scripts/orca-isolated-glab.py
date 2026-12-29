"""Exercise glab's absolute endpoint handling using a disposable local HTTP fixture."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading


class Fixture(BaseHTTPRequestHandler):
    def respond(self):
        data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.server.received.append((self.command, self.path, data))
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"iid":4}')

    do_GET = do_POST = respond

    def log_message(self, *args):
        pass


for authority in ("sample.invalid", "sample.invalid:8443"):
    with tempfile.TemporaryDirectory() as home, HTTPServer(("127.0.0.1", 0), Fixture) as server:
        server.received = []
        threading.Thread(target=server.serve_forever, daemon=True).start()
        host = "127.0.0.1:%d" % server.server_port
        config = Path(home) / "config.yml"
        config.write_text(f"""check_update: false
hosts:
    {authority}:
        api_protocol: http
        api_host: {host}
        user: engineer
        token: fixture
""")
        config.chmod(0o600)
        env = dict(HOME=home, PATH=os.environ["PATH"], GLAB_CONFIG_DIR=home, GLAB_NO_PROMPT="1",
                   GITLAB_HOST="http://" + authority, GLAB_CHECK_UPDATE="false", GLAB_SEND_TELEMETRY="false",
                   HTTP_PROXY="http://127.0.0.1:1", HTTPS_PROXY="http://127.0.0.1:1")
        user = subprocess.check_output(["glab", "config", "get", "user", "--global", "--host", authority],
                                       cwd=home, env=env, timeout=5)
        assert user.strip() == b"engineer"
        for prefix in ("site-a", "site-b"):
            repo = f"/{prefix}/api/v4/projects/team%2Fservice"
            for method, suffix in (("GET", "/repository/branches/employee%2Ffix"),
                                   ("POST", "/merge_requests"), ("GET", "/merge_requests/4")):
                path = repo + suffix
                args = ["glab", "api"]
                if ":" not in authority:
                    args.extend(["--hostname", authority])
                if method == "POST":
                    args.extend(["--method", "POST"])
                args.append("http://" + host + path)
                if method == "POST":
                    args.extend(["-f", "source_branch=employee/fix", "-f", "target_branch=main", "-f", "title=Draft: Local"])
                out = subprocess.check_output(args, cwd=home, env=env, timeout=8)
                assert json.loads(out)["iid"] == 4
                assert server.received[-1][:2] == (method, path), server.received[-1][:2]
                if method == "POST":
                    assert json.loads(server.received[-1][2])["source_branch"] == "employee/fix"
                print(authority, method, path, "OK")
        assert len(server.received) == 6
        server.shutdown()
