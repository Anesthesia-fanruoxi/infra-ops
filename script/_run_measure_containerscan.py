# -*- coding: utf-8 -*-
"""跑 script/measure_containerscan.html 量台：无头 Edge 截图 + 断言随截图输出。

本机 Edge 的 --dump-dom 不产出 stdout（GUI 子系统程序，见 _run_measure_impact.py 的同款注释），
所以断言写在页面固定的 #out 里，靠截图读。

用法：
  python script/_run_measure_containerscan.py                 # 1440x900 + 1024x720，引擎就绪
  python script/_run_measure_containerscan.py --ready=0       # 引擎未就绪（提示条形态）
  python script/_run_measure_containerscan.py 1600 1000       # 自定义视口

每次运行新建 Edge 临时 profile，结束自动删掉。
"""
import os
import shutil
import subprocess
import sys
import tempfile
import time

EDGE = r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"
HERE = os.path.dirname(os.path.abspath(__file__))
PAGE = "file:///" + os.path.join(HERE, "measure_containerscan.html").replace("\\", "/")
SHOTS = os.path.join(HERE, "_shots")
DEFAULT_VIEWPORTS = [(1440, 900), (1024, 720)]


def wait_file(path, timeout=25.0):
    """Edge 是 GUI 子系统程序：启动器先返回，截图文件随后落盘，必须等。"""
    deadline = time.time() + timeout
    while time.time() < deadline:
        if os.path.exists(path) and os.path.getsize(path) > 0:
            return True
        time.sleep(0.3)
    return False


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


def main():
    args = sys.argv[1:]
    viewports = DEFAULT_VIEWPORTS
    if len(args) >= 2 and args[0].isdigit() and args[1].isdigit():
        viewports = [(int(args[0]), int(args[1]))]
    fact = ""
    for a in args:
        if a.startswith("--ready="):
            fact = "ready=" + a.split("=", 1)[1]
    url = PAGE + ("?" + fact if fact else "")
    if not os.path.exists(EDGE):
        print("找不到 Edge：%s" % EDGE)
        return 1
    os.makedirs(SHOTS, exist_ok=True)

    bad = 0
    for w, h in viewports:
        profile = tempfile.mkdtemp(prefix="edge-cscan-")
        tag = "notready" if fact == "ready=0" else "ready"
        path = os.path.join(SHOTS, "containerscan_%s_%dx%d.png" % (tag, w, h)).replace("\\", "/")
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
