#!/bin/sh
# Run once from the real Impo computer command tool after read-only preparation.
set -eu
cd "$(dirname "$0")/.."
exec .venv-impo/bin/python -m impo_devices.usb_acceptance execute
