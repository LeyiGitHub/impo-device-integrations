"""Build the reviewed native dance candidate offline; never connect or deploy."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import py_compile


def prepare(baseline, output):
    repo = Path(__file__).resolve().parent.parent
    release = repo / 'deploy/reachy-long-dance'
    hashes = json.loads((release / 'baseline.json').read_text())
    for name, digest in hashes.items():
        if hashlib.sha256((baseline / name).read_bytes()).hexdigest() != digest:
            raise ValueError('Native source changed; review ' + name)
    output.mkdir(mode=0o700)
    files = {'dance.py': (release / 'dance.py').read_text(),
             'dynamics.py': (release / 'dynamics.py').read_text(),
             'reachy_dance_catalogue.py': (repo / 'reachy_dance_catalogue.py').read_text()}
    substitutions = {
        'dance_prepare.py': [
            ('from .dance import MOVES, ROUTINES, DanceRoutine',
             'from .dance import PREPARABLES, DanceRoutine'),
            ('(*ROUTINES, *MOVES)', 'PREPARABLES'),
            ('    except (MotionError, OSError, ValueError):\n        prepared = motion._prepare_recording(clip)',
             '    except (MotionError, OSError, ValueError):\n'
             '        from .reachy_dance_catalogue import PHRASES\n'
             '        if data["name"] in PHRASES:\n'
             '            raise  # Never bypass stage dynamics checks via a cache fallback.\n'
             '        prepared = motion._prepare_recording(clip)')],
        'dance_cache.py': [
            ('("dance.py", "motion.py", "dance_cache.py", "dance_prepare.py")',
             '("dance.py", "motion.py", "dance_cache.py", "dance_prepare.py", "reachy_dance_catalogue.py", "dynamics.py")'),
            ('from scipy.spatial.transform import Rotation\n',
             'from scipy.spatial.transform import Rotation\nfrom .dynamics import validate as validate_stage_dynamics\n'),
            ('            return heads, antennas, bodies\n',
             '            validate_stage_dynamics(clip, heads, antennas, bodies, motion.RECORDING_HZ)\n'
             '            return heads, antennas, bodies\n'),
            ('    checksum = hashlib.sha256(\n',
             '    validate_stage_dynamics(clip, heads, antennas, bodies, motion.RECORDING_HZ)\n'
             '    checksum = hashlib.sha256(\n')],
    }
    for name, changes in substitutions.items():
        source = (baseline / name).read_text()
        for old, new in changes:
            expected = 2 if old == '(*ROUTINES, *MOVES)' else 1
            if source.count(old) != expected:
                raise ValueError('Integration point changed: ' + name)
            source = source.replace(old, new)
        files[name] = source
    motion = (baseline / 'motion.py').read_text()
    old = ('for a, b in zip(stable_antennas, measured["antennas"])\n'
           '                    )\n                    <= 0.5')
    new = ('for a, b in zip(stable_antennas, measured["antennas"])\n'
           '                    )\n'
           '                    # Stationary antenna feedback spans about 0.7 deg.\n'
           '                    # Match _settled_snapshot; target tolerance remains 7 deg.\n'
           '                    <= 1.0')
    if motion.count(old) != 1:
        raise ValueError('Motion endpoint integration point changed')
    files['motion.py'] = motion.replace(old, new)
    patch = []
    for name, source in files.items():
        (output / name).write_text(source)
        py_compile.compile(str(output / name), doraise=True)
        before = (baseline / name).read_text() if (baseline / name).exists() else ''
        patch.extend(difflib.unified_diff(before.splitlines(True), source.splitlines(True),
                                        fromfile='a/' + name, tofile='b/' + name))
    (output / 'native.patch').write_text(''.join(patch))


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('baseline', type=Path)
    p.add_argument('output', type=Path)
    args = p.parse_args()
    prepare(args.baseline, args.output)
