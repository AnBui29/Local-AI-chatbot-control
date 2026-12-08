"""Bật/tắt Bot Control Plane — một file duy nhất.

Gộp toàn bộ logic của ``web.py`` (start/stop/status) và cửa sổ điều khiển
``web_ui.py``. Chạy:

    python web_ui.py

Cửa sổ sẽ hiện nút Bật / Tắt. Web chạy nền độc lập: đóng cửa sổ không tắt
web, bấm "Tắt web" mới dừng. Log ghi ra ``data/logs/web.log``.
"""

from __future__ import annotations

import json
import hashlib
import os
import platform
import re
import signal
import shutil
import socket
import subprocess
import sys
import threading
import time
import tkinter as tk
import urllib.error
import urllib.request
import webbrowser
import zipfile
from pathlib import Path

for _stream in (sys.stdout, sys.stderr):
    try:
        _stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
    except (AttributeError, ValueError):
        pass

ROOT = Path(__file__).resolve().parent
PID_FILE = ROOT / "data" / "control_plane.pid"
LOG_DIR = ROOT / "data" / "logs"
WEB_LOG = LOG_DIR / "web.log"
DEFAULT_PORT = 3000
GO_VERSION = "1.27.4"
GO_WINDOWS_ARCHIVES = {
    "AMD64": ("amd64", "178ab98950ac69ab25069307dc6ade79f3816e414cce95b4da166a115cde1e7e"),
    "ARM64": ("arm64", "9e7a72565792b8ab370b37ac9ac109799237abacb39ff2f541c438b963c0cc64"),
}
POLL_MS = 2000
# The API probe is rate-limited per IP. Probing every 2 s (30 req/min) from
# this window plus the dashboard's own calls produced 429s and a false
# "API chưa phản hồi"; the status only needs a slow heartbeat.
STATUS_POLL_MS = 10000


# -- process helpers -------------------------------------------------------

def _port() -> int:
    try:
        return int(os.environ.get("CONTROL_PLANE_PORT", DEFAULT_PORT))
    except (TypeError, ValueError):
        return DEFAULT_PORT


def _expected_image(name: str) -> str:
    return f"{name}.exe" if os.name == "nt" else name


def _process_image(pid: int) -> str | None:
    """Return the executable name for pid, or None when it cannot be read."""
    if pid <= 0:
        return None
    if os.name == "nt":
        try:
            result = subprocess.run(
                ["tasklist", "/FI", f"PID eq {pid}", "/NH"],
                capture_output=True,
                text=True,
                timeout=3,
            )
        except (OSError, subprocess.TimeoutExpired):
            return None
        for line in (result.stdout or "").splitlines():
            fields = line.split()
            if len(fields) >= 2 and fields[1] == str(pid):
                return fields[0]
        return None
    proc_comm = Path(f"/proc/{pid}/comm")
    try:
        if proc_comm.is_file():
            name = proc_comm.read_text(encoding="utf-8", errors="replace").strip()
            if name:
                return name
    except OSError:
        pass
    try:
        result = subprocess.run(
            ["ps", "-p", str(pid), "-o", "comm="],
            capture_output=True,
            text=True,
            timeout=3,
        )
    except (OSError, subprocess.TimeoutExpired):
        return None
    name = (result.stdout or "").strip()
    return Path(name).name if name else None


def _pid_alive(pid: int, image: str | None = None) -> bool:
    if pid <= 0:
        return False
    if os.name == "nt":
        try:
            result = subprocess.run(
                ["tasklist", "/FI", f"PID eq {pid}", "/NH"],
                capture_output=True,
                text=True,
                timeout=3,
            )
        except (OSError, subprocess.TimeoutExpired):
            # Never report a running process as dead just because tasklist was
            # slow: doing so makes the UI offer "Bật web" and start a second
            # control plane on the same port.
            return True
        for line in (result.stdout or "").splitlines():
            fields = line.split()
            if len(fields) >= 2 and fields[1] == str(pid):
                # A stale PID file must never make stop() kill an unrelated
                # process that happens to reuse the same PID.
                return image is None or fields[0].lower() == image.lower()
        return False
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    if image is None:
        return True
    name = _process_image(pid)
    # An unreadable image is treated as alive so status does not invite a
    # second control plane; stop() still requires _pid_verified().
    return name is None or name.lower() == image.lower()


def _pid_verified(pid: int, image: str) -> bool:
    """True only when pid exists and its executable matches image."""
    if pid <= 0 or not image:
        return False
    if os.name == "nt":
        try:
            result = subprocess.run(
                ["tasklist", "/FI", f"PID eq {pid}", "/NH"],
                capture_output=True,
                text=True,
                timeout=3,
            )
        except (OSError, subprocess.TimeoutExpired):
            return False
        for line in (result.stdout or "").splitlines():
            fields = line.split()
            if len(fields) >= 2 and fields[1] == str(pid):
                return fields[0].lower() == image.lower()
        return False
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    name = _process_image(pid)
    return name is not None and name.lower() == image.lower()


def _read_pid() -> int | None:
    if not PID_FILE.is_file():
        return None
    try:
        pid = int(PID_FILE.read_text(encoding="utf-8").strip())
    except (OSError, ValueError):
        return None
    return pid if _pid_alive(pid, _expected_image("controlplane")) else None


def _port_listening(port: int) -> bool:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.settimeout(0.3)
        return sock.connect_ex(("127.0.0.1", port)) == 0


def _api_ok(port: int) -> bool:
    try:
        with urllib.request.urlopen(
            f"http://127.0.0.1:{port}/api/auth/session", timeout=2.0
        ) as response:
            json.loads(response.read().decode("utf-8"))
            return True
    except urllib.error.HTTPError:
        # Any HTTP response (401/403/5xx) proves the control plane is alive.
        # Treating 401 as "API chưa phản hồi" made the GUI lie about a healthy
        # process and invited unnecessary restarts.
        return True
    except (urllib.error.URLError, OSError, ValueError):
        return False


def _launcher_log(message: str) -> None:
    LOG_DIR.mkdir(parents=True, exist_ok=True)
    with open(WEB_LOG, "a", encoding="utf-8") as handle:
        handle.write(f"[{time.strftime('%Y-%m-%d %H:%M:%S')}] {message}\n")


def _go_version(go_binary: Path) -> tuple[int, int, int] | None:
    try:
        result = subprocess.run(
            [str(go_binary), "version"],
            capture_output=True,
            text=True,
            timeout=10,
            check=True,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    version = re.search(r"\bgo(\d+)\.(\d+)\.(\d+)\b", result.stdout)
    return tuple(map(int, version.groups())) if version else None


def _ensure_go() -> Path | None:
    required = (1, 27, 2)
    bundled_go = ROOT / "tools" / "go-toolchain" / "go" / "bin" / _expected_image("go")
    candidates = [bundled_go]
    system_go = shutil.which("go")
    if system_go:
        candidates.append(Path(system_go))
    for candidate in candidates:
        version = _go_version(candidate)
        if version and version >= required:
            _launcher_log(f"Dùng Go {'.'.join(map(str, version))}: {candidate}")
            return candidate

    if os.name != "nt":
        _launcher_log("Cần Go 1.27.2 trở lên. Hãy cài Go rồi chạy lại launcher.")
        return None

    archive_info = GO_WINDOWS_ARCHIVES.get(platform.machine().upper())
    if archive_info is None:
        _launcher_log(f"Chưa hỗ trợ tự cài Go cho kiến trúc {platform.machine()}.")
        return None

    arch, expected_sha256 = archive_info
    archive_name = f"go{GO_VERSION}.windows-{arch}.zip"
    download_dir = ROOT / "tools" / "go-toolchain"
    archive_path = download_dir / archive_name
    download_dir.mkdir(parents=True, exist_ok=True)
    url = f"https://go.dev/dl/{archive_name}"
    _launcher_log(f"Đang tải Go {GO_VERSION} từ go.dev; dung lượng khoảng 80 MB.")
    digest = hashlib.sha256()
    downloaded = 0
    try:
        request = urllib.request.Request(url, headers={"User-Agent": "BotControlPlaneLauncher/1.0"})
        with urllib.request.urlopen(request, timeout=60) as response, open(archive_path, "wb") as output:
            while chunk := response.read(1024 * 1024):
                output.write(chunk)
                digest.update(chunk)
                downloaded += len(chunk)
                if downloaded % (10 * 1024 * 1024) < len(chunk):
                    _launcher_log(f"Đã tải {downloaded // (1024 * 1024)} MB Go.")
    except (OSError, urllib.error.URLError) as exc:
        archive_path.unlink(missing_ok=True)
        _launcher_log(f"Không tải được Go: {exc}")
        return None

    if digest.hexdigest() != expected_sha256:
        archive_path.unlink(missing_ok=True)
        _launcher_log("Tệp Go tải về không khớp SHA-256 chính chủ; đã hủy cài đặt.")
        return None

    try:
        with zipfile.ZipFile(archive_path) as archive:
            root = download_dir.resolve()
            for entry in archive.infolist():
                destination = (root / entry.filename).resolve()
                if not destination.is_relative_to(root):
                    raise ValueError("Đường dẫn không an toàn trong gói Go")
            archive.extractall(download_dir)
    except (OSError, ValueError, zipfile.BadZipFile) as exc:
        shutil.rmtree(download_dir / "go", ignore_errors=True)
        _launcher_log(f"Không giải nén được Go: {exc}")
        return None
    finally:
        archive_path.unlink(missing_ok=True)

    version = _go_version(bundled_go)
    if not version or version < required:
        _launcher_log("Go tải về không chạy được hoặc phiên bản không đáp ứng yêu cầu.")
        return None
    _launcher_log(f"Đã cài Go {'.'.join(map(str, version))} vào thư mục tools của dự án.")
    return bundled_go


def _build_backend() -> Path | None:
    go_binary = _ensure_go()
    if go_binary is None:
        return None

    go_dir = ROOT / "go"
    bin_dir = go_dir / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env["PATH"] = str(go_binary.parent) + os.pathsep + env.get("PATH", "")
    targets = [
        ("controlplane", "./cmd/controlplane"),
        ("cp-worker", "./cmd/cp-worker"),
    ]
    for name, package in targets:
        output = bin_dir / _expected_image(name)
        _launcher_log(f"Đang build {name}…")
        try:
            result = subprocess.run(
                [str(go_binary), "build", "-o", str(output), package],
                cwd=go_dir,
                env=env,
                capture_output=True,
                text=True,
                timeout=900,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            _launcher_log(f"Không build được {name}: {exc}")
            return None
        if result.stdout:
            _launcher_log(result.stdout.strip())
        if result.returncode != 0:
            if result.stderr:
                _launcher_log(result.stderr.strip())
            _launcher_log(f"Build {name} thất bại; xem log tại {WEB_LOG}.")
            return None
        _launcher_log(f"Đã build {name}.")
    return bin_dir / _expected_image("controlplane")


def start() -> int:
    port = _port()
    pid = _read_pid()
    if pid is not None:
        print(f"Web app đang chạy sẵn (PID {pid}) tại http://127.0.0.1:{port}")
        return 0
    if _port_listening(port):
        print(
            f"Cổng {port} đang bị tiến trình khác chiếm. "
            "Đổi CONTROL_PLANE_PORT hoặc đóng tiến trình đó rồi thử lại."
        )
        return 1

    LOG_DIR.mkdir(parents=True, exist_ok=True)
    go_binary = ROOT / "go" / "bin" / _expected_image("controlplane")
    worker_binary = ROOT / "go" / "bin" / _expected_image("cp-worker")
    if not go_binary.is_file() or not worker_binary.is_file():
        go_binary = _build_backend()
    if go_binary is None or not go_binary.is_file():
        print(f"Chưa chuẩn bị được backend. Xem log: {WEB_LOG}")
        return 1
    command = [str(go_binary)]

    child_env = os.environ.copy()
    registration_key = "CONTROL_PLANE_ALLOW_REGISTRATION"
    if registration_key in child_env:
        try:
            env_lines = (ROOT / ".env").read_text(encoding="utf-8-sig", errors="replace").splitlines()
        except OSError:
            env_lines = []
        for line in env_lines:
            key, separator, _ = line.strip().removeprefix("export ").partition("=")
            if separator and key.strip() == registration_key:
                child_env.pop(registration_key)
                break

    log_file = open(WEB_LOG, "a", encoding="utf-8")
    creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)
    try:
        process = subprocess.Popen(  # noqa: S603 - fixed local command
            command,
            cwd=str(ROOT),
            env=child_env,
            stdout=log_file,
            stderr=subprocess.STDOUT,
            creationflags=creationflags,
        )
    except OSError as exc:
        log_file.close()
        print(f"Không khởi động được web app: {exc}")
        return 1

    PID_FILE.parent.mkdir(parents=True, exist_ok=True)
    PID_FILE.write_text(str(process.pid), encoding="utf-8")

    deadline = time.time() + 30
    while time.time() < deadline:
        if process.poll() is not None:
            print(
                f"Web app thoát ngay sau khi khởi động (exit {process.returncode}). "
                f"Xem log: {WEB_LOG}"
            )
            PID_FILE.unlink(missing_ok=True)
            return 1
        if _api_ok(port):
            print(f"Web app đã sẵn sàng: http://127.0.0.1:{port} (PID {process.pid})")
            print(f"Log: {WEB_LOG}")
            try:
                webbrowser.open(f"http://127.0.0.1:{port}")
            except webbrowser.Error as exc:
                _launcher_log(f"Không tự mở được trình duyệt: {exc}")
            return 0
        time.sleep(0.5)

    print(
        f"Web app chưa phản hồi sau 30 giây (PID {process.pid}). "
        f"Xem log: {WEB_LOG}"
    )
    return 1


def stop(*, timeout: float = 20.0) -> int:
    pid = _read_pid()
    if pid is None:
        PID_FILE.unlink(missing_ok=True)
        print("Web app không chạy.")
        return 0

    expected = _expected_image("controlplane")
    if not _pid_verified(pid, expected):
        print(f"Không dừng PID {pid}: không xác minh được đây là controlplane.")
        PID_FILE.unlink(missing_ok=True)
        return 1

    print(f"Đang dừng web app (PID {pid})…")
    try:
        if os.name == "nt":
            subprocess.run(
                ["taskkill", "/PID", str(pid), "/T", "/F"],
                capture_output=True,
                text=True,
            )
        else:
            os.kill(pid, signal.SIGTERM)
    except OSError as exc:
        print(f"Không gửi được tín hiệu dừng: {exc}")

    deadline = time.time() + timeout
    while time.time() < deadline and _pid_alive(pid, expected):
        time.sleep(0.5)

    if _pid_alive(pid, expected):
        print(f"Tiến trình {pid} vẫn còn sống sau {timeout:.0f} giây.")
        return 1

    PID_FILE.unlink(missing_ok=True)
    if _port_listening(_port()):
        print(f"Lưu ý: cổng {_port()} vẫn đang được lắng nghe.")
    else:
        print("Web app đã dừng.")
    return 0


# -- GUI -------------------------------------------------------------------

class WebControlApp:
    def __init__(self, root: tk.Tk) -> None:
        self.root = root
        self.root.title("Bot Control Plane")
        self.root.resizable(False, False)
        self.root.attributes("-topmost", False)
        self._busy = False

        # Design system: Dark slate + status colors
        bg = "#0F172A"
        card_bg = "#1B2336"
        fg = "#F8FAFC"
        muted = "#94A3B8"
        border = "#475569"
        accent = "#22C55E"
        danger = "#EF4444"
        warning = "#F59E0B"

        self.root.configure(bg=bg)
        
        # Main container with padding
        container = tk.Frame(root, bg=card_bg, padx=24, pady=24)
        container.pack(fill="both", expand=True, padx=16, pady=16)

        # Header section
        header_frame = tk.Frame(container, bg=card_bg)
        header_frame.pack(fill="x", pady=(0, 20))

        title = tk.Label(
            header_frame, text="Bot Control Plane", bg=card_bg, fg=fg,
            font=("Segoe UI", 16, "bold"),
        )
        title.pack(side="left")

        # Status section
        status_frame = tk.Frame(container, bg=card_bg)
        status_frame.pack(fill="x", pady=(0, 16))

        status_inner = tk.Frame(status_frame, bg=bg, padx=16, pady=12, highlightbackground=border, highlightthickness=1)
        status_inner.pack(fill="x")

        self.status_dot = tk.Label(status_inner, text="●", bg=bg, fg=muted, font=("Segoe UI", 14))
        self.status_dot.pack(side="left", padx=(0, 12))

        self.status_text = tk.Label(
            status_inner, text="Đang kiểm tra…", bg=bg, fg=muted,
            font=("Segoe UI", 11), anchor="w",
        )
        self.status_text.pack(side="left", fill="x", expand=True)

        # URL section
        url_frame = tk.Frame(container, bg=card_bg)
        url_frame.pack(fill="x", pady=(0, 20))

        self.url_label = tk.Label(
            url_frame, text="", bg=card_bg, fg=accent,
            font=("Segoe UI", 10), cursor="hand2", anchor="w",
        )
        self.url_label.pack(fill="x")
        self.url_label.bind("<Button-1>", self._open_browser)
        self.url_label.bind("<Enter>", lambda e: self.url_label.configure(fg="#4ADE80"))
        self.url_label.bind("<Leave>", lambda e: self.url_label.configure(fg=accent))

        # Buttons section
        button_frame = tk.Frame(container, bg=card_bg)
        button_frame.pack(fill="x", pady=(0, 20))

        button_font = ("Segoe UI", 11, "bold")
        
        self.start_btn = tk.Button(
            button_frame, text="▶  Bật web", command=self._on_start,
            bg=accent, fg="#0F172A", activebackground="#16A34A", activeforeground="#0F172A",
            relief="flat", font=button_font, cursor="hand2", bd=0,
            padx=20, pady=10,
        )
        self.start_btn.pack(side="left", expand=True, fill="x", padx=(0, 8))

        self.stop_btn = tk.Button(
            button_frame, text="■  Tắt web", command=self._on_stop,
            bg=danger, fg="#FFFFFF", activebackground="#DC2626", activeforeground="#FFFFFF",
            relief="flat", font=button_font, cursor="hand2", bd=0,
            padx=20, pady=10,
        )
        self.stop_btn.pack(side="left", expand=True, fill="x", padx=(8, 0))

        # Log section
        log_frame = tk.Frame(container, bg=card_bg)
        log_frame.pack(fill="x")

        log_label = tk.Label(
            log_frame, text="Log gần nhất", bg=card_bg, fg=muted,
            font=("Segoe UI", 9), anchor="w",
        )
        log_label.pack(fill="x", pady=(0, 8))

        log_container = tk.Frame(log_frame, bg=bg, padx=12, pady=10, highlightbackground=border, highlightthickness=1)
        log_container.pack(fill="x")

        self.log_text = tk.Label(
            log_container, text="", bg=bg, fg=muted,
            font=("Consolas", 9), wraplength=400, justify="left", anchor="w",
        )
        self.log_text.pack(fill="x")

        self.root.protocol("WM_DELETE_WINDOW", self._on_close)
        self._poll_status()
        self._tail_log()

    # -- actions -----------------------------------------------------------

    def _set_busy(self, busy: bool) -> None:
        self._busy = busy
        state = "disabled" if busy else "normal"
        self.start_btn.configure(state=state)
        self.stop_btn.configure(state=state)

    def _run_bg(self, fn) -> None:
        def worker():
            try:
                fn()
            finally:
                self.root.after(0, lambda: self._set_busy(False))
        threading.Thread(target=worker, daemon=True).start()

    def _on_start(self) -> None:
        if self._busy:
            return
        self._set_busy(True)
        self.status_text.configure(text="Đang bật…", fg="#94A3B8")
        self._run_bg(start)

    def _on_stop(self) -> None:
        if self._busy:
            return
        self._set_busy(True)
        self.status_text.configure(text="Đang tắt…", fg="#94A3B8")
        self._run_bg(stop)

    def _open_browser(self, _event=None) -> None:
        if not _api_ok(_port()):
            return
        os.startfile(f"http://127.0.0.1:{_port()}")  # noqa: S606

    # -- status ------------------------------------------------------------

    def _poll_status(self) -> None:
        if not self._busy:
            # The PID file is the source of truth. A busy or slow API must not
            # make a live control plane look stopped, otherwise the operator
            # starts it again and the bot replays its backlog.
            pid = _read_pid()
            api = _api_ok(_port()) if pid is not None else False
            if pid is not None:
                if api:
                    self.status_dot.configure(fg="#22C55E")
                    self.status_text.configure(text=f"Đang chạy (PID {pid})", fg="#22C55E")
                    self.url_label.configure(text=f"http://127.0.0.1:{_port()}")
                else:
                    self.status_dot.configure(fg="#F59E0B")
                    self.status_text.configure(text=f"Đang chạy (PID {pid}) · API chưa phản hồi", fg="#F59E0B")
                    self.url_label.configure(text=f"http://127.0.0.1:{_port()}")
            elif _port_listening(_port()):
                self.status_dot.configure(fg="#F59E0B")
                self.status_text.configure(text=f"Cổng {_port()} đang bận · không rõ tiến trình", fg="#F59E0B")
                self.url_label.configure(text="")
            else:
                self.status_dot.configure(fg="#64748B")
                self.status_text.configure(text="Đã tắt", fg="#94A3B8")
                self.url_label.configure(text="")
        self.root.after(STATUS_POLL_MS, self._poll_status)

    def _tail_log(self) -> None:
        line = ""
        try:
            # Read only the tail. readlines() on the whole log every 2 s froze
            # the window once web.log grew large.
            with open(WEB_LOG, "rb") as handle:
                handle.seek(0, os.SEEK_END)
                size = handle.tell()
                handle.seek(max(0, size - 8192))
                data = handle.read().decode("utf-8", "replace")
            lines = data.splitlines()
            if lines:
                line = lines[-1].strip()
        except OSError:
            pass
        self.log_text.configure(text=line[-160:] if line else "")
        self.root.after(POLL_MS, self._tail_log)

    def _on_close(self) -> None:
        # Đóng cửa sổ KHÔNG tắt web: web chạy nền độc lập (đúng yêu cầu:
        # có nút để tắt thay vì bị mất cùng cửa sổ).
        self.root.destroy()


def main() -> int:
    root = tk.Tk()
    try:
        scale = root.winfo_fpixels("1i") / 96
    except tk.TclError:
        scale = 1.0
    if scale and abs(scale - 1.0) > 0.01:
        root.tk.call("tk", "scaling", scale)
    app = WebControlApp(root)
    root.eval("set ::tk::alwaysShowTabs 0")
    center = lambda: root.eval(
        'wm geometry . +[expr {int((([winfo screenwidth .]-[winfo width .])/2))}]+'
        '[expr {int((([winfo screenheight .]-[winfo height .])/2))}]'
    )
    root.after(50, center)
    app  # noqa: B018 - keep reference alive with root
    root.mainloop()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
