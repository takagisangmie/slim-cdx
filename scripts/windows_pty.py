"""64-bit Windows ConPTY driver. All I/O goes through the real console host."""
import _winapi as win
import ctypes as ct
from ctypes import wintypes as wt
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import time

kernel = ct.WinDLL("kernel32", use_last_error=True)


class Startup(ct.Structure):
    _fields_ = [("cb", wt.DWORD), ("padding", ct.c_byte * 100), ("attrs", wt.LPVOID)]


class Process(ct.Structure):
    _fields_ = [("process", wt.HANDLE), ("thread", wt.HANDLE), ("pid", wt.DWORD), ("tid", wt.DWORD)]


def check(ok):
    if not ok:
        raise ct.WinError(ct.get_last_error())


def console():
    modes = []
    for fd in (-10, -11, -12):
        mode = wt.DWORD()
        check(kernel.GetConsoleMode(wt.HANDLE(win.GetStdHandle(fd)), ct.byref(mode)))
        modes.append(mode.value)
    return [kernel.GetConsoleCP(), kernel.GetConsoleOutputCP(), *modes]


def host(shell, *args):
    # Preserve a separate observer while the shell and CLI share this console.
    ctrl = ct.WINFUNCTYPE(wt.BOOL, wt.DWORD)(lambda event: event == 0)
    check(kernel.SetConsoleCtrlHandler(ctrl, True))
    check(kernel.SetConsoleCP(936))
    check(kernel.SetConsoleOutputCP(936))
    before = console()
    snapshots = []
    # Read modes inside the same shell before it resets its own flags on exit.
    # Only hardcoded options from this test module are passed to the shell.
    os.environ.update(PTY_PY=sys.executable, PTY_OBSERVER=str(Path(__file__).resolve()))
    if shell == "cmd":
        probe = '"%PTY_PY%" -B "%PTY_OBSERVER%" --snapshot '
        cmd = 'cmd.exe /d /v:on /s /c "' + probe + 'before & slim-cdx.exe ' + ' '.join(args) + (
            ' & set rc=!errorlevel! & ' + probe + 'after & exit /b !rc!"')
    else:
        probe = '& $env:PTY_PY -B $env:PTY_OBSERVER --snapshot '
        cmd = ["pwsh.exe", "-NoLogo", "-NoProfile", "-Command",
               "chcp.com 936 > $null; " + probe + "before; & slim-cdx.exe " + " ".join(args)
               + "; $rc=$LASTEXITCODE; " + probe + "after; exit $rc"]
    child = subprocess.Popen(cmd)
    while child.poll() is None:
        sample = console()
        if not snapshots or snapshots[-1] != sample:
            snapshots.append(sample)
        time.sleep(.025)
    pids = (wt.DWORD * 64)()
    count = kernel.GetConsoleProcessList(pids, len(pids))
    Path("../console.json").write_text(json.dumps(dict(
        before=before, during=snapshots, after=console(), code=child.returncode,
        shell_before=json.loads(Path("../before.json").read_text()),
        shell_after=json.loads(Path("../after.json").read_text()),
        leftover=[pid for pid in pids[:count] if pid != os.getpid()])))
    return child.returncode


class Terminal:
    def __init__(self, shell, args, cwd, env):
        assert ct.sizeof(wt.HANDLE) == 8
        self.data = bytearray()
        self.info = Process()
        self.pty = wt.HANDLE()
        reader, self.input = win.CreatePipe(None, 0)
        self.output, writer = win.CreatePipe(None, 0)
        hr = kernel.CreatePseudoConsole(160 | (45 << 16), wt.HANDLE(reader), wt.HANDLE(writer),
                                        0, ct.byref(self.pty))
        if hr:
            raise OSError(f"CreatePseudoConsole: {hr:#x}")
        win.CloseHandle(reader)
        win.CloseHandle(writer)
        size = ct.c_size_t()
        kernel.InitializeProcThreadAttributeList(None, 1, 0, ct.byref(size))
        self.attrs = ct.create_string_buffer(size.value)
        check(kernel.InitializeProcThreadAttributeList(self.attrs, 1, 0, ct.byref(size)))
        check(kernel.UpdateProcThreadAttribute(self.attrs, 0, 0x20016, self.pty,
                                              ct.c_size_t(ct.sizeof(self.pty)), None, None))
        si = Startup(cb=ct.sizeof(Startup), attrs=ct.addressof(self.attrs))
        command = ct.create_unicode_buffer(subprocess.list2cmdline(
            [sys.executable, "-B", str(Path(__file__).resolve()), shell, *args]))
        block = ct.create_unicode_buffer("".join(f"{k}={v}\0" for k, v in sorted(env.items())) + "\0")
        self.reader = threading.Thread(target=self.drain, daemon=True)
        self.reader.start()
        saved = {fd: win.GetStdHandle(fd) for fd in (-10, -11, -12)}
        try:
            for fd in saved:
                check(kernel.SetStdHandle(fd, None))
            check(kernel.CreateProcessW(None, command, None, None, False, 0x80400, block,
                                        str(cwd), ct.byref(si), ct.byref(self.info)))
        finally:
            for fd, handle in saved.items():
                check(kernel.SetStdHandle(fd, wt.HANDLE(handle)))

    def drain(self):
        while True:
            try:
                data, _ = win.ReadFile(self.output, 65536)
            except OSError:
                return
            if not data:
                return
            self.data.extend(data)

    def text(self, offset=0):
        text = bytes(self.data[offset:]).decode("utf-8", "replace")
        return re.sub(r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\].*?(?:\x07|\x1b\\))", "", text)

    def send(self, text):
        start = len(self.data)
        win.WriteFile(self.input, text.encode("utf-8"))
        return start

    def expect(self, token, start=0, timeout=16):
        until = time.monotonic() + timeout
        while time.monotonic() < until:
            if token in self.text(start):
                return self.text(start)
            if win.WaitForSingleObject(self.info.process, 30) == win.WAIT_OBJECT_0:
                break
        raise AssertionError(f"missing {token!r} in {self.text(start)[-800:]!r}")

    def exited(self, seconds=8):
        return win.WaitForSingleObject(self.info.process, int(seconds * 1000)) == win.WAIT_OBJECT_0

    def close(self):
        if not self.exited(.1):
            win.TerminateProcess(self.info.process, 1)
        kernel.ClosePseudoConsole(self.pty)
        kernel.DeleteProcThreadAttributeList(self.attrs)
        self.reader.join(3)
        for handle in (self.info.process, self.info.thread, self.input, self.output):
            win.CloseHandle(handle)


if __name__ == "__main__":
    if sys.argv[1] == "--snapshot":
        Path(f"../{sys.argv[2]}.json").write_text(json.dumps(console()))
        sys.exit(0)
    sys.exit(host(*sys.argv[1:]))
