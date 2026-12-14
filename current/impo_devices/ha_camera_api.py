"""Home Assistant requests and bounded JPEG responses for allowlisted cameras."""
import base64
from datetime import datetime, timezone
import hashlib
from io import BytesIO
import json
import os
import urllib.error
import urllib.request
import uuid

from .ha_camera import CameraError, MAX_BYTES

def request(path, timeout, body=None, limit=1024*1024):
    token = os.environ.get("SUPERVISOR_TOKEN")
    if not token:
        raise CameraError("ha_authorization_unavailable")
    req = urllib.request.Request("http://supervisor/core/api/" + path,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            data = response.read(limit+1)
    except (OSError, ValueError) as exc:
        raise CameraError("camera_ha_request_failed_" + str(getattr(exc, "code", type(exc).__name__))) from None
    if len(data) > limit:
        raise CameraError("camera_response_too_large")
    return data


def snapshot(camera, metadata, timeout):
    from PIL import Image
    started = datetime.now(timezone.utc).isoformat()
    raw = request("camera_proxy/" + camera, timeout, limit=4194304)
    received = datetime.now(timezone.utc).isoformat()
    try:
        with Image.open(BytesIO(raw)) as image:
            if image.format != "JPEG" or image.width * image.height > 16000000:
                raise CameraError("invalid_camera_frame")
            image.thumbnail((960, 960))
            width, height = image.size
            out = BytesIO()
            image.convert("RGB").save(out, format="JPEG", quality=82)
    except OSError:
        raise CameraError("invalid_camera_frame") from None
    data = out.getvalue()
    if len(data) > MAX_BYTES:
        raise CameraError("camera_frame_too_large")
    return {"format": "jpeg-base64", "data_base64": base64.b64encode(data).decode(),
            "source": camera, **metadata, "width": width, "height": height,
            "sha256": hashlib.sha256(data).hexdigest(), "photo_id": uuid.uuid4().hex, "reused": False,
            "capture_started_at": started, "captured_at": received, "frame_received_at": received}
