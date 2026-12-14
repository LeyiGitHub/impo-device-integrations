"""Additional continuity/velocity policy for the new stage phrases only.

These are conservative programme limits, not claimed hardware maximums.
Raise a distinct exception so IK fallback never bypasses this rejection.
"""
import numpy as np
from scipy.spatial.transform import Rotation

from .reachy_dance_catalogue import PHRASES


class StageDynamicsError(RuntimeError):
    pass


def validate(clip, heads, antennas, bodies, hz):
    if clip.preparation_spec not in PHRASES:
        return
    rotations = Rotation.from_matrix(heads[:, :3, :3])
    angular = np.degrees((rotations[1:] * rotations[:-1].inv()).magnitude()) * hz
    linear = np.linalg.norm(np.diff(heads[:, :3, 3], axis=0), axis=1) * hz
    antenna = np.abs(np.degrees(np.diff(antennas, axis=0))) * hz
    body = np.abs(np.degrees(np.diff(bodies))) * hz
    values = [angular, linear, antenna, body]
    limits = [120., .18, 220., 45.]
    names = ['head_rotation_deg_s', 'translation_m_s', 'antenna_deg_s', 'body_deg_s']
    for name, values, limit in zip(names, values, limits):
        if not np.isfinite(values).all() or np.any(values > limit + 1e-7):
            raise StageDynamicsError('Stage source exceeds programme velocity policy: ' + name)
