#!/usr/bin/env python3
"""Extract redacted timing evidence. Reads logs only; never contacts a device.

Durations use ESP monotonic milliseconds within one boot, never host capture
timestamps. Missing events remain null. `voice note` means enqueue, not delivery.
The SDK's M_RELEASE is not physical PTT UP; recover intermediate marks relative
to the logged M_SENT boundary and label them as derived (millisecond rounding).
"""
import argparse
import csv
import datetime as dt
import hashlib
import json
from pathlib import Path
import re


def extract(path):
    turns, commands, preflight = [], [], []
    active = say = pending = None
    wall = None
    last_ms = None
    boot = 0
    interrupt = None
    rows = path.read_text(errors="replace").splitlines()
    for lineno, raw in enumerate(rows, 1):
        match = re.search(r"(\d{4}-\d\d-\d\dT[^ ]+)", raw)
        if match:
            try:
                wall = dt.datetime.fromisoformat(match[1]).astimezone(dt.timezone(dt.timedelta(hours=8))).isoformat()
            except ValueError:
                pass
        match = re.search(r"[IWE] \((\d+)\) ([^:]+): (.*)", raw)
        if not match:
            continue
        ms, tag, msg = int(match[1]), match[2], match[3]
        if last_ms is not None and ms < last_ms - 1000:
            boot += 1
            active = say = pending = interrupt = None
        last_ms = ms
        if msg == "PTT down":
            pending = {"press_ms": ms, "wall_capture_approx": wall, "press_line": lineno}
            interrupt = None
        if msg in ("reply interrupted", "speaker.say interrupted by talk key"):
            interrupt = ms
            target = active if msg == "reply interrupted" else say
            if target:
                target["interrupted_ms"] = ms
                target["status"] = "interrupted"
        opened = re.search(r"registered Link stream (\d+): POST /chat/stream request=(\S+)", msg)
        if opened:
            active = {"source": path.name, "boot": boot, "request_id": opened[2],
                      "stream": int(opened[1]), "open_ms": ms, "open_line": lineno,
                      "status": "incomplete", "kind": "interrupt" if interrupt is not None else "ordinary",
                      **(pending or {})}
            if interrupt is not None and pending:
                active["local_stop_handling_ms"] = interrupt - pending["press_ms"]
            turns.append(active)
        if msg == "PTT up" and active and "release_ms" not in active:
            active["release_ms"] = ms
            active["release_line"] = lineno
        if msg.startswith("turn failed:"):
            if active and active.get("status") == "incomplete":
                active.update(failed_ms=ms, error=msg.split(": ", 1)[1], status="failed")
            else:
                preflight.append({"source": path.name, "boot": boot, "at_ms": ms,
                                  "line": lineno, "error": msg.split(": ", 1)[1],
                                  "wall_capture_approx": wall, "request_id": None})
        if active:
            if msg.startswith("voice note:"):
                active["enqueue_ms"] = ms
                active["enqueue_line"] = lineno
                m = re.search(r"voice note: ([\d.]+)s, (\d+) byte request", msg)
                if m:
                    active.update(recorded_seconds=float(m[1]), request_bytes=int(m[2]))
            elif msg.startswith("chat/stream ack: user message "):
                active.update(ack_ms=ms, user_message_id=msg.split()[-1])
            elif msg.startswith("message ") and " done (" in msg:
                active.setdefault("text_done_ms", ms)
                active.setdefault("reply_message_id", msg.split()[1])
                active.setdefault("logged_text_length", int(re.search(r"\((\d+) chars", msg)[1]))
            elif "POST /tts request=" in msg and "text_done_ms" in active:
                active.setdefault("tts_request_ms", ms)
            elif msg.startswith("reply audio: WAV"):
                active.setdefault("wav_header_ms", ms)
            elif msg.startswith("reply audio after "):
                active.setdefault("first_play_loop_pcm_ms", ms)
            elif msg.startswith("timing (ms after release):"):
                active["sdk_offsets_ms"] = {key: int(value) for key, value in re.findall(r"(\w+) \+(\d+)", msg)}
            elif msg.startswith("impo reply:"):
                active["play_loop_end_ms"] = ms
                m = re.search(r"impo reply: ([\d.]+)s of audio", msg)
                if m:
                    active["pcm_duration_seconds"] = float(m[1])
                if active["status"] == "incomplete":
                    active["status"] = "software_complete"
        m = re.search(r"invoke request: command=speaker.say id=(\S+)", msg)
        if m:
            say = {"source": path.name, "boot": boot, "invoke_id": m[1],
                   "received_ms": ms, "receive_line": lineno, "wall_capture_approx": wall,
                   "status": "received", "app_submit_ms": None, "actual_audible_ms": None}
            commands.append(say)
        if say and "tts_request_ms" not in say and "POST /tts request=" in msg:
            say["tts_request_ms"] = ms
        if say and msg.startswith("say: WAV"):
            say.setdefault("wav_header_ms", ms)
        if say and msg == "say: decoded":
            say.setdefault("decoder_end_ms", ms)
        if say and "wav_header_ms" in say and "speaker nonzero PCM reached I2S" in msg:
            say.setdefault("first_nonzero_i2s_ms", ms)

    for t in turns:
        marks = t.get("sdk_offsets_ms", {})
        if "sent" in marks and "enqueue_ms" in t:
            origin = t["enqueue_ms"] - marks["sent"]
            t["sdk_release_derived_ms"] = origin
            for key, name in [("text", "first_text_derived_ms"), ("mp3", "first_audio_bytes_derived_ms"), ("audio", "first_decode_pcm_derived_ms")]:
                if key in marks:
                    t[name] = origin + marks[key]
            if "release_ms" in t:
                t["sdk_release_offset_from_ptt_ms"] = origin - t["release_ms"]
        boundaries = [("release_ms", "enqueue_ms", "release_to_enqueue"),
                      ("enqueue_ms", "ack_ms", "enqueue_to_ack"),
                      ("ack_ms", "text_done_ms", "ack_to_text_done"),
                      ("text_done_ms", "first_play_loop_pcm_ms", "text_done_to_pcm"),
                      ("release_ms", "first_play_loop_pcm_ms", "release_to_pcm"),
                      ("release_ms", "failed_ms", "release_to_failure"),
                      ("release_ms", "first_text_derived_ms", "release_to_first_text"),
                      ("first_text_derived_ms", "text_done_ms", "first_text_to_done"),
                      ("first_play_loop_pcm_ms", "play_loop_end_ms", "play_loop_elapsed")]
        t["durations_seconds"] = {name: round((t[b] - t[a]) / 1000, 3) if a in t and b in t else None
                                  for a, b, name in boundaries}
        t["actual_audible_seconds"] = None
    for c in commands:
        c["durations_seconds"] = {name: round((c[b] - c[a]) / 1000, 3) if a in c and b in c else None
                                  for a, b, name in [("received_ms", "tts_request_ms", "receive_to_tts"),
                                                     ("tts_request_ms", "first_nonzero_i2s_ms", "tts_to_i2s"),
                                                     ("received_ms", "wav_header_ms", "receive_to_wav"),
                                                     ("tts_request_ms", "wav_header_ms", "tts_to_wav"),
                                                     ("received_ms", "first_nonzero_i2s_ms", "receive_to_i2s")]}
    return turns, commands, preflight


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("logs", nargs="+", type=Path)
    ap.add_argument("--output", type=Path, required=True)
    args = ap.parse_args()
    data = {"schema": 1, "firmware": "0.1.4 (log provenance; no new flash)",
            "generated_utc": dt.datetime.now(dt.timezone.utc).isoformat(),
            "timing_basis": "ESP monotonic ms within boot; first PCM is not audible onset",
            "sources": [], "turns": [], "commands": [], "preflight_failures": []}
    for p in args.logs:
        data["sources"].append({"file": p.name, "sha256": hashlib.sha256(p.read_bytes()).hexdigest()})
        turns, commands, preflight = extract(p)
        data["turns"].extend(turns)
        data["commands"].extend(commands)
        data["preflight_failures"].extend(preflight)
    args.output.mkdir(parents=True, exist_ok=True)
    manual_path = args.output / "manual-observations.json"
    if manual_path.exists():
        data["manual"] = json.loads(manual_path.read_text())
        for observation in data["manual"].get("observations", []):
            for turn in data["turns"]:
                if observation.get("request_id") == turn["request_id"]:
                    turn["actual_audible_seconds"] = observation.get("release_to_audible_seconds_approx")
                    turn["audible_measurement_method"] = "user stopwatch, approximate; no calibrated error bound"
            for command in data["commands"]:
                if observation.get("invoke_id") == command["invoke_id"]:
                    command["app_to_audible_seconds_approx"] = observation.get("app_to_audible_seconds_approx")
    (args.output / "latency-data.json").write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")
    fields = ["request_id", "source", "boot", "kind", "status", "wall_capture_approx",
              "release_to_enqueue", "enqueue_to_ack", "ack_to_text_done", "text_done_to_pcm",
              "release_to_pcm", "release_to_failure", "release_to_first_text", "first_text_to_done",
              "play_loop_elapsed", "actual_audible_seconds"]
    with (args.output / "latency-turns.csv").open("w", newline="", encoding="utf-8-sig") as f:
        writer = csv.DictWriter(f, fieldnames=fields)
        writer.writeheader()
        for t in data["turns"]:
            flat = {**t, **t["durations_seconds"]}
            writer.writerow({k: flat.get(k) for k in fields})
    with (args.output / "latency-commands.csv").open("w", newline="", encoding="utf-8-sig") as f:
        fields = ["invoke_id", "source", "boot", "receive_to_tts", "tts_to_wav", "receive_to_wav",
                  "receive_to_i2s", "app_to_audible_seconds_approx"]
        writer = csv.DictWriter(f, fieldnames=fields)
        writer.writeheader()
        for command in data["commands"]:
            flat = {**command, **command["durations_seconds"]}
            writer.writerow({k: flat.get(k) for k in fields})
    print(json.dumps({"turns": len(data["turns"]), "commands": len(data["commands"]),
                      "preflight_failures": len(data["preflight_failures"])}))


if __name__ == "__main__":
    main()
