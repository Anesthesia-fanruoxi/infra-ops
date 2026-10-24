# -*- coding: utf-8 -*-
"""跑 script/measure_hostsec_note.html 量台：无头 Edge 截图（断言随截图输出）。

用法：
  python script/_run_measure_hostsec_note.py                 # 三个场景 × 1440x900
  python script/_run_measure_hostsec_note.py --mode=append   # 只跑一个场景
  python script/_run_measure_hostsec_note.py 1024 720        # 自定义视口

场景：note（分析前补充）、append（结果后追加）、ai（只开 AI 弹框看背景条）。
"""
import os
import shutil
import subprocess
import sys
import tempfile
import time

EDGE = r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"
HERE = os.path.dirname(os.path.abspath(__file__))
PAGE = "file:///" + os.path.join(HERE, "measure_hostsec_note.html").replace("\\", "/")
SHOTS = os.path.join(HERE, "_shots")
MODES = ["note", "append", "ai"]
VIEWPORT = (1440, 900)


def wait_file(path, timeout=25.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if os.path.exists(path) and os.path.getsize(path) > 0:
            return True
        time.sleep(0.3)
    return False


def main():
    args = sys.argv[1:]
    modes = MODES
    viewport = VIEWPORT
    for a in args:
        if a.startswith("--mode="):
            modes = [a.split("=", 1)[1]]
    if len(args) >= 2 and args[0].isdigit() and args[1].isdigit():
        viewport = (int(args[0]), int(args[1]))
    if not os.path.exists(EDGE):
        print("找不到 Edge：%s" % EDGE)
        return 1
    os.makedirs(SHOTS, exist_ok=True)

    w, h = viewport
    bad = 0
    for mode in modes:
        profile = tempfile.mkdtemp(prefix="edge-hsnote-")
        path = os.path.join(SHOTS, "hostsec_note_%s_%dx%d.png" % (mode, w, h)).replace("\\", "/")
        cmd = [
            EDGE, "--headless=new", "--disable-gpu", "--no-sandbox", "--no-first-run",
            "--user-data-dir=%s" % profile,
            "--window-size=%d,%d" % (w, h),
            "--virtual-time-budget=20000",
            "--hide-scrollbars",
            "--screenshot=%s" % path,
            PAGE + "?mode=" + mode,
        ]
        try:
            p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=180)
            ok = wait_file(path)
            print("%-7s -> %s (%s) rc=%d" % (
                mode, path, "%d bytes" % os.path.getsize(path) if ok else "NO FILE", p.returncode))
            if not ok:
                bad += 1
        finally:
            shutil.rmtree(profile, ignore_errors=True)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
