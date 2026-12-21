#!/usr/bin/env python3
"""Record API responses from the checksum-verified v0.1.0 release binary."""

import http.server
import json
import pathlib
import re
import select
import sqlite3
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request

PASSPHRASE = "Test SDF Network ; September 2015"
LATEST_LEDGER = 5062915


class RPCHandler(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if request["method"] == "getNetwork":
            result = {"passphrase": PASSPHRASE, "protocolVersion": 30}
        elif request["method"] == "getLatestLedger":
            result = {"sequence": LATEST_LEDGER, "protocolVersion": 30}
        else:
            result = {}
        body = json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, _format, *_args):
        return


def decode_fixture(db_path):
    with sqlite3.connect(db_path) as db:
        updated = db.execute(
            "UPDATE sync_state SET value = '2' WHERE key = 'schema_version'"
        ).rowcount
        if updated != 1:
            raise RuntimeError(f"expected one schema_version row, updated {updated}")
    manifest_path = pathlib.Path(db_path).parent / "manifest.json"
    return json.loads(manifest_path.read_text())


def request_json(url):
    try:
        with urllib.request.urlopen(url, timeout=10) as response:
            return response.status, json.loads(response.read())
    except urllib.error.HTTPError as error:
        return error.code, json.loads(error.read())


def main(binary, fixture_dir, output_path):
    fixture_dir = pathlib.Path(fixture_dir)
    manifest = decode_fixture(fixture_dir / "fixture.db")
    rpc = http.server.ThreadingHTTPServer(("127.0.0.1", 0), RPCHandler)
    threading.Thread(target=rpc.serve_forever, daemon=True).start()
    process = subprocess.Popen(
        [
            binary,
            "serve",
            "--network",
            "testnet",
            "--db",
            str(fixture_dir / "fixture.db"),
            "--addr",
            "127.0.0.1:0",
            "--rpc-url",
            f"http://127.0.0.1:{rpc.server_port}",
        ],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    try:
        deadline = time.monotonic() + 10
        line = ""
        while time.monotonic() < deadline:
            if process.poll() is not None:
                raise RuntimeError(f"released server exited: {process.stderr.read()}")
            ready, _, _ = select.select([process.stdout], [], [], deadline - time.monotonic())
            if not ready:
                break
            line = process.stdout.readline()
            if line:
                break
        match = re.search(r"127\.0\.0\.1:(\d+)", line)
        if not match:
            raise RuntimeError(f"unexpected server startup output: {line!r}")
        base = f"http://127.0.0.1:{match.group(1)}"
        requests = {
            "health": "/v1/health",
            "contracts_declared": "/v1/contracts",
            "contracts_declared_sep41": "/v1/contracts?implements=41",
            "contract_token": f"/v1/contracts/{manifest['token']}",
            "history_upgraded": f"/v1/contracts/{manifest['upgraded']}/history",
            "wasm_token_full_sep": f"/v1/wasm/{manifest['full_hash']}",
            "seps": "/v1/seps",
            "stats": "/v1/stats",
            "error_not_found": f"/v1/contracts/{manifest['unknown']}",
            "error_bad_request": "/v1/wasm/NOT-A-HASH",
        }
        recordings = {}
        for name, path in requests.items():
            status, body = request_json(base + path)
            if not isinstance(body, dict):
                raise RuntimeError(f"{name}: response body is not a JSON object")
            recordings[name] = {"status": status, "body": body}
        output = pathlib.Path(output_path)
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_text(json.dumps(recordings, indent=2, sort_keys=True) + "\n")
        print(f"recorded {len(recordings)} responses with sep47idx v0.1.0")
    finally:
        process.terminate()
        process.wait(timeout=10)
        rpc.shutdown()
        rpc.server_close()


if __name__ == "__main__":
    if len(sys.argv) != 4:
        raise SystemExit("usage: record-v0.1.0-api.py BINARY FIXTURE_DIR OUTPUT")
    main(*sys.argv[1:])
