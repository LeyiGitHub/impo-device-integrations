"""Reachy state recorder for the shared, pinned Impo link implementation."""
from impo_devices.link import MonitoredLinkSession, tolerant_connect
import reachy_bridge as bridge


class CheckedLinkSession(MonitoredLinkSession):
    def __init__(self, **kwargs):
        super().__init__(recorder=lambda state: bridge.atomic_json(bridge.STATE / "link-state.json", state), **kwargs)
