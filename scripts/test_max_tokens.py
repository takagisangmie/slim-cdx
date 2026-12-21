"""Offline exec regression probe. Run against a built slim-cdx binary."""

import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest


ROOT = Path(__file__).resolve().parents[1]
EXE = Path(os.environ.get("SLIM_CDX_BIN", ROOT / "bin" / ("slim-cdx.exe" if os.name == "nt" else "slim-cdx"))).resolve()
LIMIT = 16384


def events(index, reason, blocks):
    yield {"type": "message_start", "message": {
        "id": f"response_{index}", "type": "message", "role": "assistant",
        "usage": {"input_tokens": 7644, "cache_read_input_tokens": 13056},
    }}
    for i, (kind, value) in enumerate(blocks):
        block = {"type": kind}
        if kind == "tool_use":
            block.update(id=f"call_{index}_{i}", name="apply_patch", input={})
            delta = {"type": "input_json_delta", "partial_json": value}
        else:
            block[kind] = ""
            delta = {"type": f"{kind}_delta", kind: value}
        yield {"type": "content_block_start", "index": i, "content_block": block}
        yield {"type": "content_block_delta", "index": i, "delta": delta}
        yield {"type": "content_block_stop", "index": i}
    yield {"type": "message_delta", "delta": {"stop_reason": reason},
           "usage": {"output_tokens": LIMIT if reason == "max_tokens" else 32}}
    yield {"type": "message_stop"}


def patch(name):
    return "tool_use", json.dumps({"input": f"*** Begin Patch\n*** Add File: {name}\n+ok\n*** End Patch"})


DONE = ("end_turn", [("text", "RECOVERED")])
EMPTY = ("max_tokens", [])
CUT = ("max_tokens", [("text", "prior text"), patch("must-not-exist"),
                      ("tool_use", '{"input":"CUT_SENTINEL')])


class Probe(unittest.TestCase):
    def invoke(self, replies, provider="anthropic"):
        requests = []
        endpoint = {"anthropic": "/v1/messages", "openai": "/v1/chat/completions",
                    "responses": "/v1/responses"}[provider]

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                n = len(requests)
                request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                requests.append(request)
                if self.path != endpoint or n >= len(replies):
                    self.send_error(400, "unexpected request")
                    return
                if provider == "anthropic":
                    payload = "".join(
                        f"event: {v['type']}\ndata: {json.dumps(v)}\n\n"
                        for v in events(n, *replies[n])
                    ).encode()
                else:
                    payload = replies[n].encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        work = ROOT / "target"
        work.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=work) as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
            root = Path(tmp)
            for child in ("workspace", "home", "temp", "codex"):
                (root / child).mkdir()
            env = {k: v for k, v in os.environ.items() if not k.upper().startswith(
                ("ANTHROPIC_", "OPENAI_", "CODEX_", "SLIM_CDX_", "RUST_LOG"))}
            base_url = f"http://127.0.0.1:{server.server_port}"
            if provider == "anthropic":
                env.update(ANTHROPIC_API_KEY="mock-only", ANTHROPIC_MODEL="deepseek-v4.1-flash",
                           ANTHROPIC_BASE_URL=base_url)
            else:
                env.update(OPENAI_API_KEY="mock-only", OPENAI_BASE_URL=base_url + "/v1")
            env.update(NO_PROXY="127.0.0.1,localhost", CODEX_HOME=str(root / "codex"),
                       HOME=str(root / "home"), USERPROFILE=str(root / "home"),
                       APPDATA=str(root / "home"), LOCALAPPDATA=str(root / "home"),
                       TEMP=str(root / "temp"), TMP=str(root / "temp"), TMPDIR=str(root / "temp"))
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                proc = subprocess.run(
                    [str(EXE), "exec", "--provider", provider, "--skip-git-repo-check",
                     "--ephemeral", "--json", "--context-window", "64000", "--max-tokens", str(LIMIT),
                     # Fixed loopback responses operate only on this disposable workspace.
                     "--dangerously-bypass-approvals-and-sandbox", "Complete the requested edits."],
                    cwd=root / "workspace", env=env, stdin=subprocess.DEVNULL, capture_output=True,
                    encoding="utf-8", errors="replace", timeout=90,
                )
            finally:
                server.shutdown()
                thread.join()
            files = {p.name: p.read_bytes() for p in (root / "workspace").iterdir() if p.is_file()}
        output = proc.stdout + proc.stderr
        print(f"{self.id()}: requests={len(requests)}, exit={proc.returncode}, files={list(files)}")
        self.assertEqual(len(requests), len(replies), output[-1400:])
        for request in requests:
            if provider != "responses":
                self.assertEqual(request["max_tokens"], LIMIT)
            self.assertNotIn("CUT_SENTINEL", json.dumps(request))
        return proc.returncode, requests, output, files

    def test_empty_output_recovers(self):
        code, requests, output, _ = self.invoke([EMPTY, DONE])
        self.assertEqual(code, 0, output)
        self.assertIn("max_tokens", json.dumps(requests[1]["messages"][-1]))
        self.assertIn("RECOVERED", output)
        completed = [json.loads(line) for line in output.splitlines() if '"type":"turn.completed"' in line]
        self.assertEqual(len(completed), 1, output)
        self.assertEqual(completed[0]["usage"]["output_tokens"], LIMIT + 32)

    def test_cut_batch_is_discarded_and_complete_followup_runs(self):
        code, requests, output, files = self.invoke([CUT, ("tool_use", [patch("created.txt")]), DONE])
        self.assertEqual(code, 0, output)
        next_input = json.dumps(requests[1]["messages"])
        self.assertIn("prior text", next_input)
        self.assertNotIn("must-not-exist", next_input)
        self.assertNotIn("must-not-exist", files)
        self.assertEqual(files.get("created.txt", b"").strip(), b"ok", output[-1600:])
        self.assertIn("RECOVERED", output)

    def test_round_five_fourth_step_recovers_without_replaying_prior_edits(self):
        edits = [("tool_use", [patch(f"step{i}.txt")]) for i in range(3)]
        code, requests, output, files = self.invoke([*edits, EMPTY, DONE])
        self.assertEqual(code, 0, output)
        self.assertEqual(set(files), {f"step{i}.txt" for i in range(3)})
        self.assertEqual(len(requests[3]["messages"]), 7)
        self.assertIn("max_tokens", json.dumps(requests[4]["messages"][-1]))
        self.assertEqual(output.count('"type":"turn.completed"'), 1)
        self.assertIn("RECOVERED", output)

    def test_empty_followup_cannot_mask_the_truncation(self):
        code, _, output, _ = self.invoke([EMPTY, ("end_turn", [])])
        self.assertNotEqual(code, 0, output)
        self.assertIn("max_tokens_truncated", output)
        self.assertIn("turn.failed", output)

    def test_invalid_batch_without_a_limit_is_not_retried_or_executed(self):
        code, _, output, files = self.invoke([("tool_use", CUT[1])])
        self.assertNotEqual(code, 0, output)
        self.assertIn("turn.failed", output)
        self.assertNotIn("must-not-exist", files)

    def test_exhaustion_fails_exec(self):
        code, _, output, files = self.invoke([EMPTY, ("max_tokens", [("thinking", "working")]), CUT])
        self.assertNotEqual(code, 0, output)
        self.assertIn("max_tokens_truncated", output)
        self.assertIn("turn.failed", output)
        self.assertNotIn("turn.completed", output)
        self.assertNotIn("must-not-exist", files)

    def test_chat_length_recovers(self):
        def chat(reason, text):
            chunk = {"id": reason, "choices": [{"delta": {"content": text}, "finish_reason": reason}]}
            return f"data: {json.dumps(chunk)}\n\ndata: [DONE]\n\n"

        code, requests, output, _ = self.invoke(
            [chat("length", "partial"), chat("stop", "RECOVERED")], provider="openai")
        self.assertEqual(code, 0, output)
        self.assertIn("partial", json.dumps(requests[1]["messages"]))
        self.assertIn("RECOVERED", output)

    def test_native_responses_incomplete_stays_terminal(self):
        # Native Responses can already have run tools before response.incomplete.
        body = "".join(f"data: {json.dumps(event)}\n\n" for event in [
            {"type": "response.created", "response": {"id": "native"}},
            {"type": "response.incomplete", "response": {
                "id": "native", "incomplete_details": {"reason": "max_output_tokens"}}},
        ])
        code, _, output, _ = self.invoke([body], provider="responses")
        self.assertNotEqual(code, 0, output)
        self.assertIn("max_output_tokens", output)
        self.assertIn("turn.failed", output)


if __name__ == "__main__":
    unittest.main(verbosity=2)
