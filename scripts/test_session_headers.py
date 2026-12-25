"""Loopback gateway contract test for the installed slim-cdx executable."""
import json
import os
import re
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from test_max_tokens import EXE, ROOT, events, patch

PATHS = {"anthropic": "/v1/messages", "chat": "/v1/chat/completions", "responses": "/v1/responses"}
BLOCKED = {"originator", "openai-beta", "thread-id", "x-client-request-id"}


def response(api, n, step):
    rid = f"resp_{n}"
    text = f"reply_{n}"
    tool = step == "tool"
    arguments = patch("loop.txt")[1]
    if api == "anthropic":
        reason = {"cut": "max_tokens", "tool": "tool_use"}.get(step, "end_turn")
        blocks = [("tool_use", arguments)] if tool else [("text", text)]
        frames = events(n, reason, blocks)
    elif api == "chat":
        delta = {"content": text}
        if tool:
            delta = {"tool_calls": [{"index": 0, "id": rid, "type": "function",
                                     "function": {"name": "apply_patch", "arguments": arguments}}]}
        reason = {"cut": "length", "tool": "tool_calls"}.get(step, "stop")
        chunk = {"id": rid, "choices": [{"index": 0, "delta": delta, "finish_reason": reason}]}
        return f"data: {json.dumps(chunk)}\n\ndata: [DONE]\n\n".encode()
    else:
        item = {"type": "message", "role": "assistant", "id": f"msg_{n}",
                "content": [{"type": "output_text", "text": text}]}
        if tool:
            item = {"type": "custom_tool_call", "call_id": rid, "name": "apply_patch",
                    "input": json.loads(arguments)["input"]}
        frames = [{"type": "response.created", "response": {"id": rid}},
                  {"type": "response.output_item.done", "item": item},
                  {"type": "response.completed", "response": {"id": rid}}]
    return "".join(f"event: {v['type']}\ndata: {json.dumps(v)}\n\n" for v in frames).encode()


class SessionHeaders(unittest.TestCase):
    def check(self, api, *, builtin=False):
        steps = ["retry"] + ([] if api == "responses" else ["cut"]) + [
            "tool", "done", "resume", "fresh"]
        if os.name == "nt":
            steps.extend(["interactive", "compact", "after"])
        seen = []

        class Gateway(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                self.rfile.read(int(self.headers["Content-Length"]))
                n = len(seen)
                ids = self.headers.get_all("session-id") or []
                sid = ids[0] if len(ids) == 1 else ""
                names = {k.lower() for k in self.headers}
                leaked = names & BLOCKED | {k for k in names if k.startswith(("x-codex-", "x-oai-", "x-openai-"))}
                seen.append((sid, self.path, self.headers.get("x-user-setting"), leaked))
                if self.path != PATHS[api] or n >= len(steps):
                    self.send_error(400, "unexpected_request")
                    return
                if not re.fullmatch(r"[\x20-\x7e]{1,256}", sid) or sid.strip().lower() in ("", "null", "undefined"):
                    self.send_error(400, "session_id_required")
                    return
                if steps[n] == "retry":
                    self.send_error(502, "transient")
                    return
                data = response(api, n, steps[n])
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        target = ROOT / "target"
        target.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=target) as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as srv:
            root = Path(tmp)
            home, cwd, temp = root / "home", root / "work", root / "temp"
            codex = home / ".codex"
            for folder in (codex, cwd, temp):
                folder.mkdir(parents=True)
            env = {k: v for k, v in os.environ.items() if not k.upper().startswith(
                ("ANTHROPIC_", "OPENAI_", "CODEX_", "SLIM_CDX_", "RUST_LOG", "GIT_"))}
            env.update(NO_PROXY="127.0.0.1,localhost", CODEX_HOME=str(codex), LOOPBACK_KEY="mock-only",
                       HOME=str(home), USERPROFILE=str(home), APPDATA=str(home), LOCALAPPDATA=str(home),
                       TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp), GIT_CEILING_DIRECTORIES=str(root))
            base = f"http://127.0.0.1:{srv.server_port}"
            if builtin:
                provider = "openai" if api == "chat" else api
                config = f'model_provider = "{provider}"\nmodel = "gpt-5"\n'
                if api == "anthropic":
                    env.update(ANTHROPIC_API_KEY="mock-only", ANTHROPIC_BASE_URL=base)
                else:
                    env.update(OPENAI_API_KEY="mock-only", OPENAI_BASE_URL=base + "/v1")
            else:
                config = (
                    'model_provider = "loopback"\nmodel = "gpt-5"\n[model_providers.loopback]\n'
                    f'name = "loopback"\nbase_url = "{base}/v1"\n'
                    f'wire_api = "{api}"\nenv_key = "LOOPBACK_KEY"\n'
                    'http_headers = { x-user-setting = "preserved" }\n')
            (codex / "config.toml").write_text(config, encoding="utf-8")
            pump = threading.Thread(target=srv.serve_forever, daemon=True)
            pump.start()

            def run(*args):
                proc = subprocess.run([str(EXE), *args], cwd=cwd, env=env, stdin=subprocess.DEVNULL, capture_output=True,
                                      timeout=90, encoding="utf-8", errors="replace")
                self.assertEqual(proc.returncode, 0, (api, len(seen), proc.stdout[-800:], proc.stderr[-600:]))
                return proc.stdout

            # The loopback server sends one fixed patch in a disposable workspace.
            flags = ["exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox"]
            try:
                first = run(*flags, "Make the change")
                thread_id = next(e["thread_id"] for e in map(json.loads, first.splitlines())
                                 if e["type"] == "thread.started")
                self.assertEqual(len(seen), steps.index("resume"))
                self.assertEqual((cwd / "loop.txt").read_text().strip(), "ok")
                run(*flags, "resume", thread_id, "Continue")
                self.assertEqual(len(seen), steps.index("fresh"))
                run(*flags, "New conversation")
                self.assertEqual(len(seen), steps.index("fresh") + 1)
                if os.name == "nt":
                    # Piped stdin selects exec. Drive a real console for /compact.
                    from windows_pty import Terminal
                    env["PATH"] = str(EXE.parent) + os.pathsep + env.pop("PATH", env.pop("Path", ""))
                    tty = Terminal("cmd", (), cwd, env)
                    try:
                        tty.expect("slim-cdx>", timeout=60)
                        for line in ("hello", "/compact", "continue"):
                            marker = "Compaction complete" if line == "/compact" else f"reply_{len(seen)}"
                            start = tty.send(line + "\r")
                            tty.expect(marker, start, timeout=45)
                            tty.expect("slim-cdx>", tty.data.rfind(marker.encode(), start), timeout=30)
                        tty.send("/exit\r")
                        self.assertTrue(tty.exited(20))
                    finally:
                        tty.close()
            finally:
                srv.shutdown()
                pump.join()
        self.assertEqual(len(seen), len(steps))
        for sid, path, setting, leaked in seen:
            self.assertEqual(path, PATHS[api])
            self.assertEqual(setting, None if builtin else "preserved")
            if api != "responses":
                self.assertFalse(leaked)
        ids = [entry[0] for entry in seen]
        self.assertEqual(len(set(ids[:steps.index("fresh")])), 1)
        if os.name == "nt":
            self.assertEqual(len(set(ids[-3:])), 1)
        self.assertEqual(len(set(ids)), 3 if os.name == "nt" else 2)
        kind = "builtin" if builtin else "custom"
        print(f"{api} {kind}: {len(ids)} POSTs, {len(set(ids))} distinct sessions, {', '.join(steps)}")

    def test_builtin_anthropic(self):
        self.check("anthropic", builtin=True)

    def test_builtin_chat(self):
        self.check("chat", builtin=True)

    def test_builtin_responses(self):
        self.check("responses", builtin=True)

    def test_anthropic(self):
        self.check("anthropic")

    def test_chat(self):
        self.check("chat")

    def test_responses(self):
        self.check("responses")


if __name__ == "__main__":
    unittest.main(verbosity=2)
