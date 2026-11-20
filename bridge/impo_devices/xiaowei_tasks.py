"""Compatibility facade for Xiaowei; task state stays in its existing ledger.

Protocol/audio/playback remain in the Xiaowei adapter. Shared task primitives
are implemented once in delegation.py and also used by Reachy / LifeLike.
"""
from .delegation import (DELEGATE, MAX_REQUEST_CHARS, TaskError, TaskStore,
                         TaskManager, ImpoDelegateRunner, compact, validate_request)
from .delegation import tools as _tools

VERSION = "0.8.0"


def tools():
    return _tools(voice_name="小微")
