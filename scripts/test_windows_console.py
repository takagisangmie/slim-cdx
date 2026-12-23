"""Offline cmd.exe / PowerShell smoke and regression tests using CreatePseudoConsole."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import tempfile
import threading
import time
import unittest

from test_max_tokens import ROOT, EXE, events
from windows_pty import Terminal

PROMPT = "slim-cdx>"
MODEL = "mock-cjk-1"


def tool(name, args):
    data = list(events(1, "tool_use", [("tool_use", json.dumps(args, ensure_ascii=False))]))
    data[1]["content_block"]["name"] = name
    return data


@contextmanager
def workspace():
    temp = tempfile.TemporaryDirectory(dir=ROOT / "target")
    try:
        yield Path(temp.name)
    finally:
        # Windows can hold the sandbox helper image briefly after process exit.
        for attempt in range(40):
            try:
                temp.cleanup()
                break
            except PermissionError:
                if attempt == 39:
                    raise
                time.sleep(.25)


@contextmanager
def session(shell="cmd", config=None, args=(), provider="anthropic"):
    requests = []
    replies = []
    stop = threading.Event()

    class Mock(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            requests.append((self.path, body))
            reply = replies.pop(0) if replies else "你好世界 ✓ 答复完成"
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            if provider == "openai":
                chunk = {"id": "chat_1", "choices": [{"delta": {"content": reply}, "finish_reason": "stop"}]}
                self.wfile.write(f"data: {json.dumps(chunk)}\n\ndata: [DONE]\n\n".encode())
                return
            stream = reply if isinstance(reply, list) else list(events(len(requests), "end_turn", [("text", reply)]))
            for event in stream:
                if event["type"] == "message_start":
                    event["message"]["id"] = f"id_{len(requests)}"
                elif event["type"] == "content_block_start" and event["content_block"]["type"] == "tool_use":
                    event["content_block"]["id"] = f"call_{len(requests)}"
                try:
                    self.wfile.write(f"event: {event['type']}\ndata: {json.dumps(event, ensure_ascii=False)}\n\n".encode())
                    self.wfile.flush()
                except OSError:
                    break
                if reply == "正在生成" and event["type"] == "content_block_delta":
                    stop.wait(30)
                    break

    with workspace() as root, ThreadingHTTPServer(("127.0.0.1", 0), Mock) as srv:
        home, cwd, temp = root / "home", root / "work", root / "temp"
        codex = home / ".codex"
        for folder in (codex, cwd, temp):
            folder.mkdir(parents=True)
        if config is not None:
            (codex / "config.toml").write_text(config, encoding="utf-8")
        env = {k: v for k, v in os.environ.items() if not k.upper().startswith(
            ("ANTHROPIC_", "OPENAI_", "CODEX_", "SLIM_CDX_", "RUST_LOG", "GIT_"))}
        env.update(PATH=str(EXE.parent) + os.pathsep + env.pop("PATH", env.pop("Path", "")),
                   HOME=str(home), USERPROFILE=str(home), APPDATA=str(home), LOCALAPPDATA=str(home),
                   TEMP=str(temp), TMP=str(temp), CODEX_HOME=str(codex), GIT_CEILING_DIRECTORIES=str(root),
                   NO_PROXY="127.0.0.1,localhost")
        prefix = provider.upper()
        env.update({prefix + "_BASE_URL": f"http://127.0.0.1:{srv.server_port}" + ("/v1" if provider == "openai" else ""),
                    prefix + "_API_KEY": "offline-only", prefix + "_MODEL": MODEL})
        pump = threading.Thread(target=srv.serve_forever, daemon=True)
        pump.start()
        tty = Terminal(shell, args, cwd, env)
        try:
            tty.expect(PROMPT, timeout=60)
            yield tty, requests, replies, cwd
        finally:
            stop.set()
            tty.close()
            srv.shutdown()
            pump.join(2)
            print(f"{shell} config={config is not None} calls={len(requests)} workspace={list(p.name for p in cwd.iterdir())}")
            print(tty.text()[-2200:])
            if (root / "console.json").exists():
                print((root / "console.json").read_text())


class Interactive(unittest.TestCase):
    def finish(self, tty, cwd, key="/exit\r", files=()):
        tty.send(key)
        self.assertTrue(tty.exited(14), "CLI did not exit")
        report = json.loads((cwd.parent / "console.json").read_text())
        self.assertEqual(report["code"], 0, report)
        self.assertEqual(report["leftover"], [])
        self.assertEqual(report["shell_before"][:2], [936, 936])
        self.assertEqual(report["shell_after"], report["shell_before"])
        self.assertTrue(any(s[:2] == [65001, 65001] and s[3] & 4 and s[4] & 4
                            for s in report["during"]), report)
        self.assertEqual(set(p.name for p in cwd.iterdir()), set(files))
        for bad in ["WARNING:", "error:", "�", "浣犲ソ", "涓栫晫", "offline-only", "panicked at"]:
            self.assertNotIn(bad, tty.text())

    def submit(self, tty, text):
        start = tty.send(text + "\r")
        # Editing may redraw the current prompt before the answer arrives.
        if not text.startswith("/"):
            tty.expect("你好世界 ✓ 答复完成", start, timeout=30)
            last = tty.data.rfind("答复完成".encode(), start)
            tty.expect(PROMPT, max(last, start), timeout=30)
            return tty.text(start)
        return tty.expect(PROMPT, start, timeout=30)

    def exercise(self, shell, config):
        with session(shell, config) as (t, requests, replies, cwd):
            self.assertIn("provider=anthropic", t.text())
            self.assertIn(f"model={MODEL}", t.text())
            for cmd, expected in [("/help", "Slash commands:"), ("/model", MODEL),
                                  ("/status", "anthropic"), ("/diff", "Git status unavailable")]:
                self.assertIn(expected, self.submit(t, cmd))
            self.assertFalse(requests)
            for typed, sent in [("English", "English"), ("你好世错\x7f界", "你好世界"),
                                ("ab\x1b[DX", "aXb"), ("line\\\rnext", "line\nnext"),
                                ("\x1b[200~第一行\r\n第二行\r第三行\x1b[201~", "第一行\n第二行\n第三行")]:
                self.assertIn("你好世界 ✓ 答复完成", self.submit(t, typed))
                path, request = requests[-1]
                self.assertEqual(path, "/v1/messages")
                self.assertEqual(request["model"], MODEL)
                self.assertEqual(request["messages"][-1]["content"][-1]["text"], sent)
            self.assertEqual(len(requests), 5)
            self.assertIn("cached=", self.submit(t, "/status"))
            replies.append("保留这个摘要")
            self.assertIn("Compaction complete", self.submit(t, "/compact"))
            self.assertEqual(len(requests), 6)
            self.assertIn("你好世界", self.submit(t, "after compact"))
            self.assertIn("保留这个摘要", json.dumps(requests[-1][1], ensure_ascii=False))
            self.finish(t, cwd)

    def test_bare_cmd(self):
        self.exercise("cmd", None)

    def test_config_pwsh(self):
        self.exercise("pwsh", 'model_provider = "anthropic"\n')

    def test_bare_pwsh(self):
        self.exercise("pwsh", None)

    def test_config_cmd(self):
        self.exercise("cmd", 'model_provider = "anthropic"\n')

    def test_explicit_config_wins(self):
        with session(config='model_provider = "openai"\nmodel = "local-choice"\n') as (t, requests, _, cwd):
            self.assertIn("provider=openai", t.text())
            self.assertIn("model=local-choice", t.text())
            self.assertIn("local-choice", self.submit(t, "/status"))
            self.assertFalse(requests)
            self.finish(t, cwd)

    def test_openai_only(self):
        with session("cmd", provider="openai") as (t, requests, _, cwd):
            self.assertIn("provider=openai", t.text())
            self.assertIn("你好世界", self.submit(t, "hello"))
            self.assertEqual(requests[0][0], "/v1/chat/completions")
            self.assertEqual(requests[0][1]["model"], MODEL)
            self.finish(t, cwd)

    def test_interrupt_and_idle_exit(self):
        self.interrupt("pwsh")

    def test_interrupt_cmd(self):
        self.interrupt("cmd")

    def interrupt(self, shell):
        with session(shell) as (t, requests, replies, cwd):
            replies.append("正在生成")
            t.expect("正在生成", t.send("stream\r"))
            self.assertIn("interrupt", t.expect(PROMPT, t.send("\x03")).lower())
            self.assertIn("你好世界", self.submit(t, "next"))
            self.assertEqual(len(requests), 2)
            self.finish(t, cwd, key="\x03")

    def test_tools(self):
        with session() as (t, requests, replies, cwd):
            cmd = ("[Console]::Out.WriteLine('OUT'+[char]0x8f93+[char]0x51fa);"
                   "[Console]::Error.WriteLine('ERR'+[char]0x9519+[char]0x8bef)")
            replies.extend([tool("exec_command", {"cmd": cmd}),
                            tool("apply_patch", {"input": "*** Begin Patch\n*** Add File: 标记.txt\n+你好世界\n*** End Patch"}),
                            "工具完成"])
            start = t.send("test the tools\r")
            t.expect("Approve command?", start)
            t.send("y\r")
            until = time.monotonic() + 35
            while time.monotonic() < until and "工具完成" not in t.text(start):
                if "Approve file change?" in t.text(start):
                    t.send("y\r")
                    break
                time.sleep(.05)
            result = t.expect(PROMPT, start)
            self.assertIn("工具完成", result)
            self.assertEqual(len(requests), 3)
            tool_result = json.dumps(requests[1][1]["messages"][-1], ensure_ascii=False)
            for text in ["OUT输出", "ERR错误"]:
                self.assertIn(text, tool_result)
                self.assertIn(text, result)
            self.assertEqual((cwd / "标记.txt").read_text(encoding="utf-8").strip(), "你好世界")
            replies.extend([tool("exec_command", {"cmd": "Set-Content forbidden.txt rejected"}), "已拒绝"])
            start = t.send("reject this\r")
            t.expect("Approve command?", start)
            self.assertIn("已拒绝", t.expect(PROMPT, t.send("n\r")))
            self.finish(t, cwd, files=("标记.txt",))


if __name__ == "__main__":
    unittest.main(verbosity=2)
