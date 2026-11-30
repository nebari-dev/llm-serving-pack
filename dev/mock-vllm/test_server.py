"""The mock vLLM server reads a request body sent with Content-Length or chunked.

Envoy forwards a large body upstream chunked (no Content-Length) on the
LLMModel path, so the mock must read both, as vLLM does. Starts server.py on
a free local port and sends a 1 MiB body each way; both must be answered 200
with the usage computed from the whole prompt.

Run: python3 dev/mock-vllm/test_server.py
"""

import http.client
import json
import os
import socket
import subprocess
import sys
import time
import unittest
from pathlib import Path

SERVER = Path(__file__).resolve().parent / "server.py"
BODY_CHARS = 1024 * 1024
CHUNK = 64 * 1024


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class MockServerBodies(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.port = free_port()
        env = {k: v for k, v in os.environ.items() if k not in ("TLS_CERT_FILE", "TLS_KEY_FILE")}
        env["PORT"] = str(cls.port)
        cls.server = subprocess.Popen([sys.executable, str(SERVER)], env=env, stdout=subprocess.DEVNULL)
        deadline = time.monotonic() + 10
        while True:
            try:
                socket.create_connection(("127.0.0.1", cls.port), timeout=1).close()
                break
            except OSError:
                if time.monotonic() > deadline:
                    cls.server.kill()
                    raise
                time.sleep(0.1)

    @classmethod
    def tearDownClass(cls):
        cls.server.terminate()
        cls.server.wait(timeout=10)

    def post(self, body: bytes, *, chunked: bool):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=20)
        try:
            if chunked:
                parts = (body[i:i + CHUNK] for i in range(0, len(body), CHUNK))
                conn.request("POST", "/v1/chat/completions", body=parts, encode_chunked=True,
                             headers={"Content-Type": "application/json"})
            else:
                conn.request("POST", "/v1/chat/completions", body=body,
                             headers={"Content-Type": "application/json"})
            response = conn.getresponse()
            return response.status, json.loads(response.read())
        finally:
            conn.close()

    def body(self) -> bytes:
        return json.dumps({"model": "test/big", "messages": [{"role": "user", "content": "x" * BODY_CHARS}]}).encode()

    def check(self, chunked: bool):
        status, answer = self.post(self.body(), chunked=chunked)
        self.assertEqual(status, 200)
        self.assertEqual(answer["model"], "test/big")  # the body was read, not taken as empty
        self.assertEqual(answer["usage"]["prompt_tokens"], BODY_CHARS // 4 + 1)

    def test_content_length_body(self):
        self.check(chunked=False)

    def test_chunked_body(self):
        self.check(chunked=True)


if __name__ == "__main__":
    unittest.main()
