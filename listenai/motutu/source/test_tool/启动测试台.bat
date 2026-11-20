@echo off
chcp 65001 >nul
title ARCS-MINI V2.1 综合测试台
setlocal
cd /d "%~dp0"

set PYTHON_CMD=
for %%P in (py python python3) do (
    if not defined PYTHON_CMD (
        %%P -c "import sys; sys.exit(0 if sys.version_info >= (3, 10) else 1)" >nul 2>&1
        if not errorlevel 1 set PYTHON_CMD=%%P
    )
)

if not defined PYTHON_CMD (
    echo.
    echo 需要 Python 3.10 或更高版本，安装时请勾选 Add Python to PATH。
    echo.
    pause
    exit /b 1
)

where adb >nul 2>&1
if errorlevel 1 (
    echo.
    echo 没有找到 adb，请先安装 Android Platform-Tools 并加入 PATH。
    echo.
    pause
    exit /b 1
)

echo 正在启动 ARCS-MINI V2.1 综合测试台，浏览器将自动打开。
%PYTHON_CMD% v2_test_bench.py %*

if errorlevel 1 (
    echo.
    echo 测试台异常退出，请保存上面的错误信息。
    pause
)

endlocal
