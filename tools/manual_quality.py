#!/usr/bin/python3 -I
"""Manual-only launcher for the isolated fixed-exit comparison."""

import json
import os
from pathlib import Path
import subprocess
import sys
from datetime import datetime

ROOT = Path(__file__).resolve().parent
USAGE = "route-quality test  测一轮（联网）    route-quality report  查看近 90 天（离线）"
STATUS = {"ok": "出口匹配", "wrong_exit": "出口不符", "unverified": "出口未确认",
          "http_error": "HTTP 错误", "timeout": "超时", "transport_error": "连接失败"}


def elapsed(value):
    return f"{value} ms" if value is not None else "—"


def run(action, root):
    if action not in ("test", "report"):
        print(USAGE)
        return 2
    cmd = [str(root / "route-monitor"), "-data", str(root)]
    if action == "report":
        if not (root / "quality.db").is_file():
            print("暂无手动记录。查看历史不会触发测试。")
            return 0
        cmd.extend(["-quality-report", "2160h"])
    else:
        print("正在比较直连和中转，完成一轮后自动退出。", flush=True)
        cmd.extend(["-quality", str(root / "paths.json")])
    result = subprocess.run(cmd, stdout=subprocess.PIPE)
    if result.returncode:
        print("本次操作未完成。请检查本机配置或订阅缓存。未自动重试。")
        return 1
    rows = json.loads(result.stdout)
    if not rows:
        print("近 90 天没有记录。")
    if action == "report":
        for row in rows:
            route = row["Relay"] or "直连"
            last = datetime.fromtimestamp(row["Last"]).strftime("%m-%d %H:%M")
            print(f'{route} → {row["Exit"]} · {row["Host"]} · 最近 {last}')
            print(f'  出口匹配 {row["Verified"]}/{row["Attempts"]}    '
                  f'P50 {elapsed(row["P50"])}    P95 {elapsed(row["P95"])}    '
                  f'P99 {elapsed(row["P99"])}')
        if rows:
            print("仅统计出口匹配的成功耗时。P95 至少需 20 次，P99 需 100 次。")
    else:
        for row in rows:
            route = row["relay"] or "直连"
            status = STATUS.get(row["status"], "未确认")
            print(f'{route} → {row["exit"]} · {row["host"]}    '
                  f'{status}    {elapsed(row["totalMs"])}')
        print("结果仅代表诊断页和出口，不代表登录或模型调用成功。")
    return 0


def main(args):
    if args == ["menu"]:
        print("东京线路观测 · 仅手动运行\n")
        print("1  测一轮    比较固定出口的直连与所有已配置中转")
        print("            用独立订阅缓存，各访问 Cloudflare 和 ChatGPT 诊断页一次")
        print("2  查看近 90 天历史（离线）\n")
        choice = input("输入 1 或 2，直接回车退出  ").strip()
        if choice not in ("1", "2"):
            return 0
        code = run("test" if choice == "1" else "report", ROOT)
        input("\n按回车关闭  ")
        return code
    if len(args) != 1 or args[0] in ("-h", "--help"):
        print(USAGE)
        return 0 if not args or args in (["-h"], ["--help"]) else 2
    return run(args[0], ROOT)


if __name__ == "__main__":
    os.umask(0o077)
    try:
        sys.exit(main(sys.argv[1:]))
    except (EOFError, KeyboardInterrupt):
        sys.exit(130)
    except (OSError, ValueError, KeyError):
        sys.exit("请检查工具目录、订阅缓存及本地数据库。")
