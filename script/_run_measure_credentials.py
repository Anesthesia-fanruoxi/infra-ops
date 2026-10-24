# -*- coding: utf-8 -*-
"""跑 script/measure_credentials.html 量台：无头 Edge 截图（断言随截图输出）。

本机 Edge 的 --dump-dom 不产出 stdout（GUI 子系统程序），断言写在页面固定的 #out 里。

用法：
  python script/_run_measure_credentials.py
  python script/_run_measure_credentials.py 1280 800
"""
import os
import shutil
import subprocess
import sys
import tempfile
import time

EDGE = r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"
HERE = os.path.dirname(os.path.abspath(__file__))
PAGE = "file:///" + os.path.join(HERE, "measure_credentials.html").replace("\\", "/")
SHOTS = os.path.join(HERE, "_shots")
DEFAULT_VIEWPORTS = [(1440, 900), (1024, 720)]


def wait_file(path, timeout=25.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if os.path.exists(path) and os.path.getsize(path) > 0:
            return True
        time.sleep(0.3)
    return False


def main():
    args = sys.argv[1:]
    viewports = DEFAULT_VIEWPORTS
    if len(args) >= 2 and args[0].isdigit() and args[1].isdigit():
        viewports = [(int(args[0]), int(args[1]))]
    if not os.path.exists(EDGE):
        print("找不到 Edge：%s" % EDGE)
        return 1
    os.makedirs(SHOTS, exist_ok=True)

    bad = 0
    for w, h in viewports:
        profile = tempfile.mkdtemp(prefix="edge-cred-")
        path = os.path.join(SHOTS, "credentials_%dx%d.png" % (w, h)).replace("\\", "/")
        cmd = [
            EDGE, "--headless=new", "--disable-gpu", "--no-sandbox", "--no-first-run",
            "--user-data-dir=%s" % profile,
            "--window-size=%d,%d" % (w, h),
            "--virtual-time-budget=20000",
            "--hide-scrollbars",
            "--screenshot=%s" % path,
            PAGE,
        ]
        try:
            p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=180)
            ok = wait_file(path)
            print("%dx%d -> %s (%s) rc=%d%s" % (
                w, h, path, "%d bytes" % os.path.getsize(path) if ok else "NO FILE", p.returncode,
                (" " + p.stderr.decode("utf-8", "replace")[:200]) if p.stderr.strip() else ""))
            if not ok:
                bad += 1
        finally:
            shutil.rmtree(profile, ignore_errors=True)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
