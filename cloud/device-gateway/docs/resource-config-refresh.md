# Device resource configuration refresh

Consumer Service calls the internal authenticated endpoint after a ready
ListenAI wake-word model becomes the device default and the platform prompt
package has been generated:

```http
POST /internal/consumer/v1/devices/{deviceId}/resource-config/refresh
X-Internal-Token: <shared token>
Content-Type: application/json

{
  "command_id": "resources:21:wake-resource-id",
  "resource": "all",
  "revision": 21
}
```

For an online AIUI device, Gateway writes this frame to the existing control
WebSocket:

```json
{
  "action": "result",
  "from": "pushup",
  "pushup": true,
  "data": {
    "device_control": {
      "command": "refresh_resources",
      "command_id": "resources:21:wake-resource-id",
      "resource": "all",
      "revision": 21
    }
  }
}
```

The HTTP response distinguishes WebSocket delivery from device application:

```json
{
  "device_id": "device-id",
  "session_id": "session-id",
  "command_id": "resources:21:wake-resource-id",
  "resource": "all",
  "revision": 21,
  "online": true,
  "delivered": true,
  "source": "device-gateway-runtime"
}
```

Offline devices return HTTP 200 with `online:false`, `delivered:false`, and
`reason:"device_offline"`. Gateway does not queue the event: the firmware's
first-online OTA check remains the durable fallback.

Repeated events are safe. Firmware rejects concurrent OTA work and verifies
the configured size and MD5 before activating resources. `resource` is an
explicit protocol enum: `wake_word` checks the recognition model,
`prompt_tone` checks the local response/system-prompt package, and `all` checks
both. Current firmware performs one complete configuration check for all three
values so the combined configuration remains atomic from the user's point of
view.
