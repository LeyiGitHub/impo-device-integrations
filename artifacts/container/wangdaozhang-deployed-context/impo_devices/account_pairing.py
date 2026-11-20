"""Current account-key pairing, verified against the official developer skill.

Source: impoai/impo-developer-skills, commit
8577fb75388273fe3b954f8933923efce7737912, scripts/impo.py.
The older browser-consent helper remains available separately in authorize.py.
"""
from __future__ import annotations

import hashlib
from pathlib import Path
import time
import uuid

from .authorize import (AuthorizationError, DEFAULT_API, _pairing, _read_private,
                        request, save_private, validate_url)
from .runtime import process_lock


def pair_account(*, api=DEFAULT_API, key, name, stable, state_dir,
                 call=request, now=time.time):
    api = validate_url(api)
    if (not isinstance(key, str) or not key.startswith("impo_dev_") or
            any(c.isspace() for c in key)):
        raise AuthorizationError("invalid_key", "Use the approved account developer key.")
    if not isinstance(name, str) or not 1 <= len(name.strip()) <= 80:
        raise AuthorizationError("invalid_name", "Use a device name of 1 to 80 characters.")
    product = stable.get("product_id", "")
    try:
        valid_product = str(uuid.UUID(product)) == product
    except (ValueError, TypeError, AttributeError):
        valid_product = False
    if not valid_product:
        raise AuthorizationError("invalid_product", "Set the verified product UUID first.")
    directory = Path(state_dir)
    if directory.is_symlink():
        raise AuthorizationError("unsafe_state", "State must not be a symbolic link.")
    with process_lock(directory):
        pair_path = directory / "pairing.json"
        if pair_path.exists() or pair_path.is_symlink():
            raise AuthorizationError("already_paired", "Existing device tokens were preserved.")
        path = directory / "account-pairing-request.json"
        expected = {"api": api, "name": name.strip(), "node_id": stable["node_id"],
                    "product_id": stable["product_id"],
                    "key_fingerprint": hashlib.sha256(key.encode()).hexdigest()}
        state = _read_private(path)
        if state and any(state.get(k) != v for k, v in expected.items()):
            raise AuthorizationError("state_conflict", "Pairing request belongs to different setup details.")
        if state is None:
            state = {**expected, "requestId": str(uuid.uuid4()), "status": "prepared"}
            save_private(path, state)
        try:
            uuid.UUID(state["requestId"])
        except (KeyError, ValueError, TypeError):
            raise AuthorizationError("invalid_state", "Invalid saved pairing request.") from None
        # Save intent before the sole request. Uncertain issuance reuses this UUID
        # when explicitly resumed; never create another pairing automatically.
        state["status"] = "issuance_unknown"
        save_private(path, state)
        status, response, _ = call(api, "/pairings", key,
                                   {"requestId": state["requestId"], "name": expected["name"]})
        if status not in {200, 201}:
            raise AuthorizationError("pairing_unconfirmed", "Pairing not confirmed (HTTP %d); saved request preserved." % status)
        pairing = _pairing(response, stable["node_id"], expected["name"], now())
        save_private(pair_path, pairing)
        state["status"] = "paired"
        save_private(path, state)
        return {"status": "paired", "request_id": state["requestId"],
                "product_id": stable["product_id"], "node_id": stable["node_id"]}
