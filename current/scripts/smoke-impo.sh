#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
IMPO_PYTHON="${IMPO_PYTHON:-.venv-impo/bin/python}"
"$IMPO_PYTHON" -m unittest discover -s tests -q
"$IMPO_PYTHON" -m impo_devices --config config/impo-devices.example.json doctor
