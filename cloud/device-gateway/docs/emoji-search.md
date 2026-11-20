# Emoji search API

`POST /v1/emoji/search` implements the response shape consumed by
`robot/src/cloud/mcp/tools/servo.c`:

The endpoint requires the robot token from `POST /v1/auth/tokens` in the
`Authorization: Bearer <token>` header. A missing, invalid, or expired token
returns HTTP 401 with `{"error":"invalid_token"}`. The PNG asset URL returned
by a successful search remains public so firmware can download it directly.

```json
{"words":"开心"}
```

Successful responses always use HTTP 200 and contain the image URL at
`data.results[0]`:

```json
{
  "code": 200,
  "data": {
    "results": ["https://gateway.example/v1/emoji/assets/noto-v1/slightly-smiling-face.png"]
  }
}
```

The response URL is derived from `DEVICE_GATEWAY_PUBLIC_BASE_URL` when set,
otherwise from the HTTP request host. By default the gateway searches the
Iconify `noto-v1` collection, downloads the selected SVG, and rasterizes it into
a 160×120 PNG at `GET /v1/emoji/assets/noto-v1/{name}.png`. Search, download, and
rasterization happen in the gateway because the firmware only decodes PNG.

`DEVICE_GATEWAY_EMOJI_SEARCH_BASE_URL` defaults to
`https://api.iconify.design`, and
`DEVICE_GATEWAY_EMOJI_SEARCH_TIMEOUT_SECONDS` defaults to 4 seconds. If the
search has no result, times out, or returns an unusable SVG, the response falls
back to `GET /v1/emoji/assets/{name}.png`, composited from the included
StackChan avatar pack. The smaller dimensions reduce the firmware PNG decoder's
RGBA pixel buffer from
307,200 bytes to 76,800 bytes and avoid its high peak-memory path. Asset
responses include an explicit `Content-Length`; the firmware network file
system requires it and does not support chunked transfer encoding.

The mapping accepts the firmware's `emoji.c` identifiers and Chinese names,
plus common state words:

| Input words | Image |
| --- | --- |
| `love`, `爱心`, `喜欢` | love |
| `sad`, `伤心`, `难过` | sad |
| `laugh`, `笑`, `开心`, `高兴`, `happy` | happy |
| `squint`, `眯眼` | squint |
| `angry`, `生气`, `愤怒` | angry |
| `eye`, `blink`, `眨眼` | blink |
| `cute`, `可爱`, `害羞` | cute |
| `sleepy`, `sleep`, `困`, `累` | sleepy |
| `thinking`, `思考`, `思索`, `沉思`, `琢磨`, `考虑`, `疑惑` | thinking |
| `listening`, `聆听` | listening |
| `interrupted`, `打断`, `中断` | interrupted |
| `neutral`, `平静`, `平和`, `淡定`, `冷静`, `放松` | neutral |
| Any other non-empty value | neutral |

Only `words` is accepted. An empty or malformed request returns HTTP 400 with
`{"error":"invalid_words"}`; an unsupported HTTP method returns 405.
