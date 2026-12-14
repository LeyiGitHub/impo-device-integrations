"""Finite stage programmes shared by the IMPO bridge and native dance owner.

Only the native owner interprets these recipes. No hardware or I/O here.
Every phrase stays within the existing 30-second recording limit.
"""

PHRASE_SECONDS = 15.0
STAGE_BPM = 80
PHRASES = {
    'stage_pulse': ('head_tilt_roll', 'groovy_sway_and_roll', 'dizzy_spin'),
    'stage_groove': ('groovy_sway_and_roll', 'dizzy_spin', 'pendulum_swing'),
    'stage_orbit': ('dizzy_spin', 'head_tilt_roll', 'uh_huh_tilt'),
    'stage_finale': ('interwoven_spirals', 'groovy_sway_and_roll'),
}
SHOWS = {
    'energy_60': {
        'name': '活力律动',
        'seconds': 60,
        'phrases': ('stage_pulse', 'stage_groove', 'stage_orbit', 'stage_finale'),
    },
    'disco_90': {
        'name': '迪斯科串烧',
        'seconds': 90,
        'phrases': ('stage_groove', 'stage_orbit', 'stage_pulse',
                    'stage_groove', 'stage_pulse', 'stage_finale'),
    },
    'showtime_120': {
        'name': '派对大秀',
        'seconds': 120,
        'phrases': ('stage_pulse', 'stage_orbit', 'stage_groove', 'stage_pulse',
                    'stage_groove', 'stage_orbit', 'stage_pulse', 'stage_finale'),
    },
}


def catalogue():
    return [{'id': key, 'name': item['name'], 'nominal_seconds': item['seconds'],
             'segments': len(item['phrases']), 'bpm': STAGE_BPM,
             'repeat_max': 1, 'audio_included': False}
            for key, item in SHOWS.items()]
