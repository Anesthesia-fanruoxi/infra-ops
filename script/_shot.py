# -*- coding: utf-8 -*-
"""通用量台截图（无头 Edge）。

用法：
  python script/_shot.py measure_hostsec_tag.html hostsec_tag_all "mode=all"
  python script/_shot.py measure_hostsec_tag.html hostsec_tag_web "mode=web" 1024 720

参数：页面文件、输出名（落在 script/_shots/ 下）、可选 query、可选宽高。
"""

import os
import shutil
import subprocess
import sys
import tempfile
import time

EDGE = r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"
HERE = os.path.dirname(os.path.abspath(__file__))
SHOTS = os.path.join(HERE, "_shots")


def wait_file(path, timeout=25.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if os.path.exists(path) and os.path.getsize(path) > 0:
            return True
        time.sleep(0.3)
    return False


def main():
    if len(sys.argv) < 3:
        print(__doc__)
        return 2
    page = sys.argv[1]
    name = sys.argv[2]
    query = sys.argv[3] if len(sys.argv) > 3 and not sys.argv[3].isdigit() else ""
    w, h = 1440, 900
    digits = [a for a in sys.argv[3:] if a.isdigit()]
    if len(digits) >= 2:
        w, h = int(digits[0]), int(digits[1])

    if not os.path.exists(EDGE):
        print("找不到 Edge：%s" % EDGE)
        return 1
    os.makedirs(SHOTS, exist_ok=True)
    url = "file:///" + os.path.join(HERE, page).replace("\\", "/")
    if query:
        url += "?" + query
    out = os.path.join(SHOTS, name + "_%dx%d.png" % (w, h)).replace("\\", "/")
    # 出图前先删同名文件：wait_file 只判「存在且非空」，上一轮的旧图会被当成本轮结果
    if os.path.exists(out):
        os.remove(out)

    profile = tempfile.mkdtemp(prefix="edge-shot-")
    cmd = [
        EDGE, "--headless=new", "--disable-gpu", "--no-sandbox", "--no-first-run",
        "--user-data-dir=%s" % profile,
        "--window-size=%d,%d" % (w, h),
        "--virtual-time-budget=20000",
        "--hide-scrollbars",
        "--screenshot=%s" % out,
        url,
    ]
    try:
        p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=180)
        ok = wait_file(out)
        print("%-24s -> %s (%s) rc=%d" % (
            name, out, "%d bytes" % os.path.getsize(out) if ok else "NO FILE", p.returncode))
        return 0 if ok else 1
    finally:
        shutil.rmtree(profile, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
