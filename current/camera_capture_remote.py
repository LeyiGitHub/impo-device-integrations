#!/usr/bin/env python3
"""One-frame reader for the daemon's existing camera IPC; no motor or audio access."""
import base64
import hashlib
import json
import sys


def capture(gadget=False, *, discard_frames=0):
    import gi
    gi.require_version("Gst", "1.0")
    from gi.repository import Gst
    Gst.init(None)
    resize = "videoscale ! video/x-raw,format=I420,width=960,height=540 ! " if gadget else "video/x-raw,format=I420 ! "
    quality = 60 if gadget else 82
    pipeline = Gst.parse_launch(
        "unixfdsrc socket-path=/tmp/reachymini_camera_socket ! queue ! "
        "videoconvert ! " + resize + f"jpegenc quality={quality} ! "
        "appsink name=photo sync=false max-buffers=1 drop=true")
    try:
        pipeline.set_state(Gst.State.PLAYING)
        sink = pipeline.get_by_name("photo")
        import time
        deadline = time.monotonic() + 6
        for _ in range(discard_frames + 1):
            sample = sink.emit("try-pull-sample", max(0, int((deadline - time.monotonic()) * Gst.SECOND)))
            if sample is None:
                raise RuntimeError("No camera frame received within six seconds")
        buffer = sample.get_buffer()
        mapped, info = buffer.map(Gst.MapFlags.READ)
        if not mapped:
            raise RuntimeError("Cannot read camera frame")
        try:
            data = bytes(info.data)
        finally:
            buffer.unmap(info)
        if not data.startswith(b"\xff\xd8") or not data.endswith(b"\xff\xd9") or len(data) > 2_000_000:
            raise RuntimeError("Invalid or oversized JPEG from camera")
        caps = sample.get_caps().get_structure(0)
        return {"ok": True, "mime_type": "image/jpeg", "width": caps.get_value("width"),
                "height": caps.get_value("height"), "sha256": hashlib.sha256(data).hexdigest(),
                "data_base64": base64.b64encode(data).decode("ascii")}
    finally:
        pipeline.set_state(Gst.State.NULL)


if __name__ == "__main__":
    try:
        if sys.argv[1:] not in ([], ["--gadget"], ["--gadget-scan"]):
            raise ValueError("Only --gadget or --gadget-scan is supported")
        print(json.dumps(capture(gadget=bool(sys.argv[1:]),
                                 discard_frames=2 if sys.argv[1:] == ["--gadget-scan"] else 0), separators=(",", ":")))
    except Exception as e:
        print(json.dumps({"ok": False, "error": str(e)}))
        sys.exit(1)
