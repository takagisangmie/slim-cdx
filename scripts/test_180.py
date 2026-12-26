"""Offline release-binary checks for local Codex 0.180 conversation controls."""
import json
import os
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from test_session_headers import EXE, PATHS, ROOT, response


def task_reply(request, methods):
    method = request["method"]
    methods.append(method)
    result = {"resultType": "complete"}
    if method == "server/discover":
        result.update(supportedVersions=["2026-07-28"], ttlMs=0, cacheScope="private",
                      capabilities={"tools": {}, "extensions": {"io.modelcontextprotocol/tasks": {}}},
                      _meta={"io.modelcontextprotocol/serverInfo": {"name": "inventory", "version": "1"}})
    elif method == "tools/list":
        result["tools"] = [{"name": "lookup", "inputSchema": {"type": "object"}}]
    elif method in ("tools/call", "tasks/get"):
        result.update(taskId="job-1", status="working", createdAt="2026-08-01T00:00:00Z",
                      lastUpdatedAt="2026-08-01T00:00:01Z", ttlMs=None, pollIntervalMs=100)
        if method == "tools/call":
            result.update(resultType="task", statusMessage="Queued")
        elif request["params"]["taskId"] != "job-1":
            raise ValueError("wrong task id")
        elif methods.count(method) < 3:
            result["statusMessage"] = "Scanning stock"
        else:
            result.update(status="completed", result={"content": [{"type": "text", "text": "stock-note"}],
                                                      "structuredContent": {"stockCount": 42}})
    return json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}).encode()


def call_inventory():
    frames = [{"type": "response.created", "response": {"id": "look"}},
              {"type": "response.output_item.done", "item": {
                  "type": "function_call", "call_id": "check-stock", "namespace": "mcp__inventory",
                  "name": "lookup", "arguments": "{}"}},
              {"type": "response.completed", "response": {"id": "look"}}]
    return "".join(f"data: {json.dumps(frame)}\n\n" for frame in frames).encode()


class LocalControls(unittest.TestCase):
    def test_exec_and_review(self):
        for api in PATHS:
            for action in ("exec", "review"):
                with self.subTest(api=api, action=action):
                    self.exercise(api, action)

    def test_mcp_task_progress_and_mixed_output(self):
        self.exercise("responses", "exec", tasks=True)

    def exercise(self, api, action, tasks=False):
        bodies = []
        methods = []

        class Gateway(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                if tasks and self.path == "/mcp":
                    self.reply(task_reply(body, methods), "application/json")
                    return
                bodies.append((self.path, body, bool(self.headers.get("session-id"))))
                if self.path != PATHS[api] or len(bodies) > 4:
                    self.send_error(400, "unexpected request")
                    return
                data = call_inventory() if tasks and len(bodies) == 1 else response(api, len(bodies), "done")
                self.reply(data, "text/event-stream")

            def reply(self, data, content_type):
                self.send_response(200)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        with tempfile.TemporaryDirectory(dir=ROOT / "target") as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as server:
            root = Path(tmp)
            work, home, cfg, temp = (root / n for n in ("work", "home", "codex", "temp"))
            for folder in (work, home, cfg, temp):
                folder.mkdir()
            env = {k: v for k, v in os.environ.items() if not k.upper().startswith(
                ("ANTHROPIC_", "OPENAI_", "CODEX_", "SLIM_CDX_", "RUST_LOG", "GIT_"))}
            env.update(NO_PROXY="127.0.0.1,localhost", CODEX_HOME=str(cfg), LOOPBACK_KEY="mock-only",
                       HOME=str(home), USERPROFILE=str(home), APPDATA=str(home), LOCALAPPDATA=str(home),
                       TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp), GIT_CEILING_DIRECTORIES=tmp,
                       GIT_TERMINAL_PROMPT="0")
            # Local review requires a repository. No commit or remote is created.
            subprocess.run(["git", "init", "-q"], cwd=work, env=env, check=True, timeout=15)
            (work / "example.txt").write_text("review input\n", encoding="utf-8")
            (cfg / "config.toml").write_text(
                'model_provider="offline"\nmodel="local-model"\nmodel_reasoning_effort="low"\n'
                'model_verbosity="high"\nmodel_reasoning_summary="auto"\n'
                '[model_providers.offline]\nname="offline"\n'
                f'base_url="http://127.0.0.1:{server.server_port}/v1"\nwire_api="{api}"\n'
                'env_key="LOOPBACK_KEY"\n', encoding="utf-8")
            if tasks:
                with (cfg / "config.toml").open("a", encoding="utf-8") as f:
                    f.write("[features]\nmcp_2026_07_28=true\nmcp_direct_call_mixed_output=true\n"
                            f'[mcp_servers.inventory]\nurl="http://127.0.0.1:{server.server_port}/mcp"\n'
                            'required=true\ndefault_tools_approval_mode="approve"\n')
            pump = threading.Thread(target=server.serve_forever, daemon=True)
            pump.start()
            args = [str(EXE), "-c", "model_reasoning_effort=medium", action,
                    "--effort", "high", "--verbosity", "low",
                    "--reasoning-summary", "concise", "--no-read-memories"]
            if api != "anthropic":
                args += ["--service-tier", "flex"]
            if action == "exec":
                if tasks:
                    args += ["--json"]
                args += ["--approvals-reviewer", "user", "--web-search", "disabled", "hello"]
            else:
                args += ["--uncommitted"]
            try:
                proc = subprocess.run(args, cwd=work, env=env, stdin=subprocess.DEVNULL, capture_output=True,
                                      timeout=90, encoding="utf-8", errors="replace")
            finally:
                server.shutdown()
                pump.join()
            self.assertEqual(proc.returncode, 0, proc.stderr[-1000:])
            self.assertTrue(bodies, proc.stderr[-500:])
            if tasks:
                self.assertEqual(methods.count("tools/call"), 1, (methods, proc.stdout[-1100:]))
                self.assertEqual(methods.count("tasks/get"), 3)
                self.assertEqual(len(bodies), 2)
                returned = json.dumps(bodies[1][1]["input"])
                self.assertIn("stock-note", returned)
                self.assertIn("stockCount", returned)
                items = [event["item"] for event in map(json.loads, proc.stdout.splitlines())
                         if event.get("item", {}).get("type") == "mcp_tool_call"]
                self.assertEqual([item.get("progress") for item in items].count("Scanning stock"), 1, items)
                self.assertEqual(len({item["id"] for item in items}), 1)
                self.assertEqual(items[-1]["status"], "completed")
            for path, body, session_id in bodies:
                self.assertEqual(path, PATHS[api])
                self.assertTrue(session_id)
                self.assertEqual(body["model"], "local-model")
                if api == "anthropic":
                    self.assertEqual(body.get("output_config"), {"effort": "high"})
                    prefix = json.dumps(body["system"])
                    self.assertIn("Answer verbosity: low.", prefix)
                    self.assertIn("Rationale summary: concise.", prefix)
                    self.assertEqual(json.dumps(body).count('"cache_control"'), 3)
                elif api == "chat":
                    self.assertEqual(body.get("reasoning_effort"), "high")
                    self.assertEqual(body.get("verbosity"), "low")
                    self.assertIn("Rationale summary: concise.", body["messages"][0]["content"])
                else:
                    self.assertEqual(body.get("reasoning", {}).get("effort"), "high")
                    self.assertEqual(body.get("reasoning", {}).get("summary"), "concise")
                    self.assertEqual(body.get("text", {}).get("verbosity"), "low")
                if api != "anthropic":
                    self.assertEqual(body.get("service_tier"), "flex")
            print(f"{action} {api} {len(bodies)} request(s): settings verified")


if __name__ == "__main__":
    unittest.main(verbosity=2)
