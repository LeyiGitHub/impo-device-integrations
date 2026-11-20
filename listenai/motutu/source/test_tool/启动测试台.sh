#!/usr/bin/env bash
# ARCS-MINI V2.1 综合测试上位机启动器（Linux / macOS）。

set -u

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR" || exit 1

PYTHON_CMD=""
for candidate in python3 python; do
    if command -v "$candidate" >/dev/null 2>&1 &&
        "$candidate" -c 'import sys; sys.exit(0 if sys.version_info >= (3, 10) else 1)' 2>/dev/null; then
        PYTHON_CMD="$candidate"
        break
    fi
done

if [ -z "$PYTHON_CMD" ]; then
    echo "需要 Python 3.10 或更高版本。"
    exit 1
fi

if ! command -v adb >/dev/null 2>&1; then
    echo "没有找到 adb，请先安装 Android Platform-Tools 并加入 PATH。"
    exit 1
fi

echo "正在启动 ARCS-MINI V2.1 综合测试台，浏览器将自动打开。"
echo "按 Ctrl-C 退出。"
exec "$PYTHON_CMD" v2_test_bench.py "$@"
