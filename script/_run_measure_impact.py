# -*- coding: utf-8 -*-
"""跑 script/measure_mysql_impact.html 量台：无头 Edge 截图（本机 --dump-dom 不产出 stdout）。

断言由页面写在固定的 #out 里（顶层大字），随截图一起输出到 script/_shots/。
用法：
  python script/_run_measure_impact.py            # 1440x900 与 1024x720 两档
  python script/_run_measure_impact.py 1600 1000  # 自定义视口

每次运行新建 Edge 临时 profile，结束自动删掉（近 300 个文件，别往库里留）。
"""
import os
import shutil
import subprocess
import sys
import tempfile
import time

EDGE = r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"
HERE = os.path.dirname(os.path.abspath(__file__))
PAGE = "file:///" + os.path.join(HERE, "measure_mysql_impact.html").replace("\\", "/")
SHOTS = os.path.join(HERE, "_shots")
DEFAULT_VIEWPORTS = [(1440, 900), (1024, 720)]


def run(w, h, profile, path, url):
    cmd = [
        EDGE, "--headless=new", "--disable-gpu", "--no-sandbox", "--no-first-run",
        "--user-data-dir=%s" % profile,
        "--window-size=%d,%d" % (w, h),
        "--virtual-time-budget=20000",
        "--hide-scrollbars",
        "--screenshot=%s" % path,
        url,
    ]
    p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=180)
    return p.returncode, p.stderr.decode("utf-8", "replace")


def wait_file(path, timeout=25.0):
    """Edge 是 GUI 子系统程序：启动器先返回，截图文件随后才落盘，必须等。"""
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
    viz = ""
    for a in args:
        if a.startswith("--viz="):
            viz = a.split("=", 1)[1]
    url = PAGE + ("?viz=" + viz if viz else "")
    if not os.path.exists(EDGE):
        print("找不到 Edge：%s" % EDGE)
        return 1
    os.makedirs(SHOTS, exist_ok=True)

    bad = 0
    for w, h in viewports:
        profile = tempfile.mkdtemp(prefix="edge-impact-")
        path = os.path.join(SHOTS, "mysql_impact_%s_%dx%d.png" % (viz or "alter57", w, h)).replace("\\", "/")
        try:
            rc, err = run(w, h, profile, path, url)
            ok = wait_file(path)
            print("%dx%d -> %s (%s) rc=%d%s" % (
                w, h, path, "%d bytes" % os.path.getsize(path) if ok else "NO FILE", rc,
                (" " + err[:200]) if err.strip() else ""))
            if not ok:
                bad += 1
        finally:
            shutil.rmtree(profile, ignore_errors=True)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
