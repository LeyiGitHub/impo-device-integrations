"""Quiet IMPO dispatch policy; explicit media output remains available."""
import time

STANDBY_PHRASE = '安静待命'


def enabled(runtime):
    return bool(getattr(runtime.settings, 'impo_dispatch_only', False))


def status(runtime):
    caps = getattr(runtime, 'capabilities', None)
    return {'mode': 'dispatch_only' if enabled(runtime) else 'interactive',
            'automatic_voice_wake_enabled': not enabled(runtime),
            'microphone_dialogue_enabled': not enabled(runtime),
            'explicit_impo_speech_enabled': True,
            'native_posture': getattr(caps, 'posture', None),
            'local_standby': {'phrase': STANDBY_PHRASE,
                'available_when': 'interactive_without_playback',
                'last_result': getattr(runtime, '_local_standby_result', None)},
            'persistent': True}


async def handle_keyword(runtime, keyword):
    """Consume one local control keyword without submitting an agent request.

    Quiet mode itself still skips KWS. Never preempt explicit media, a game,
    editor, enrollment or foreground motion to implement this voice policy.
    """
    if keyword != STANDBY_PHRASE:
        return False
    def record(state, reason=''):
        runtime._local_standby_result = {'state': state, 'reason': reason,
                                        'at_unix_ms': round(time.time() * 1000)}
        runtime.event('LOCAL_STANDBY_' + state.upper())
    if enabled(runtime):
        record('already_active')
        return True
    caps = getattr(runtime, 'capabilities', None)
    owner = getattr(runtime, 'impo_capabilities', None)
    task = getattr(owner, 'task', None)
    playing = getattr(runtime, 'player', None)
    blocked = ((caps and caps.status.get('motion_busy')) or
               getattr(getattr(runtime, 'editor', None), 'active', False) or
               getattr(getattr(runtime, 'local_game', None), 'active', False) or
               getattr(runtime, 'enrollment', None) is not None or
               task is not None and not task.done() or
               playing is not None and playing.playing())
    if blocked:
        # This is a local control phrase, never a new cloud question even if
        # another explicit task currently prevents the policy change.
        routes = getattr(runtime, 'voice_routes', None)
        if routes:
            routes._clear_audio()
        record('blocked', 'controller_or_owned_playback_busy')
        return True
    try:
        await change(runtime, 'dispatch_only', fail_closed=True)
    except Exception as error:
        record('failed', type(error).__name__)
    else:
        record('entered')
    return True


async def hold_awake(runtime):
    caps = getattr(runtime, 'capabilities', None)
    if caps is None:
        return {'awake': False, 'error': 'native_motion_unavailable'}
    await caps.set_awake(True)
    # Use the existing owner to hold the awake pose. This suspends background
    # tracking/breathing while leaving finite IMPO motion and media available.
    await caps.stop(hold=True)
    return {'awake': caps.posture == 'awake', 'posture': caps.posture}


async def change(runtime, mode, *, fail_closed=False):
    if mode not in {'dispatch_only', 'interactive'}:
        raise ValueError('unknown_speech_policy')
    runtime.settings.impo_dispatch_only = mode == 'dispatch_only'
    try:
        runtime.settings.save(runtime.config_path)
    except Exception:
        if fail_closed and mode == 'dispatch_only':
            # Storage failure must not leave a voice-stop request listening.
            # Keep quiet in RAM, end this conversation once, report failure.
            await runtime.sleep('LOCAL_STANDBY_SAVE_FAILED')
        raise
    if mode == 'interactive' and runtime.capabilities:
        runtime.capabilities.apply_scene_effects()
    await runtime.sleep('IMPO_SPEECH_POLICY_CHANGED')
    return status(runtime)
