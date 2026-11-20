#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
exec .venv-impo/bin/python -m impo_devices health arcs-mini
