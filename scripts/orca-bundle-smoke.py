"""Smoke an unpacked Next server with a fresh environment, via loopback only."""
import os
from pathlib import Path
import socket
import subprocess
import sys
import time
import http.client

root = Path(sys.argv[1]).resolve()
subprocess.run(["shasum", "-a", "256", "-c", "SHA256SUMS"], cwd=root, check=True, stdout=subprocess.DEVNULL)
with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
env = dict(PATH=os.environ["PATH"], HOSTNAME="127.0.0.1", PORT=str(port),
           NEXT_TELEMETRY_DISABLED="1", NODE_ENV="production", CONTROL_API_URL="http://127.0.0.1:1")
server = subprocess.Popen(["node", "server.js"], cwd=root/"web", env=env)
try:
    for _ in range(80):
        if server.poll() is not None:
            raise RuntimeError("standalone server stopped")
        try:
            conn = http.client.HTTPConnection("127.0.0.1",port,timeout=3)
            conn.request("GET","/sign-in")
            response=conn.getresponse()
            if response.status!=200 or b"<html" not in response.read():
                raise RuntimeError("sign-in failed "+str(response.status))
            print("Standalone sign-in HTTP 200")
            break
        except ConnectionRefusedError:
            time.sleep(.25)
    else:
        raise RuntimeError("startup timeout")
finally:
    server.terminate()
    server.wait(timeout=10)
