// Cube-only bridge from the registered Link task to the existing voice task.
// The callback never blocks Link or mutates the voice state. A bounded queue
// copies frames; overflow fails the connection rather than losing audio/events.
#pragma once

struct cube_rx_packet {
    uintptr_t token;
    int status;
    bool end;
    size_t len;
    uint8_t data[1];
};

static QueueHandle_t cube_rx_queue;
static std::atomic<uintptr_t> cube_rx_tokens[MAX_STREAMS]{};
static uintptr_t cube_rx_serial;  // voice task only
static std::atomic<size_t> cube_rx_bytes{0};
static std::atomic<bool> cube_rx_failed{false};
static constexpr size_t CUBE_RX_LIMIT = 1024 * 1024;

static bool cube_rx_init()
{
    if (!cube_rx_queue)
        cube_rx_queue = xQueueCreateWithCaps(128, sizeof(cube_rx_packet *), MALLOC_CAP_SPIRAM);
    return cube_rx_queue != nullptr;
}

static uintptr_t cube_rx_activate(size_t slot)
{
    // Bottom three bits are the slot; the remaining bits prevent late frames
    // from a cancelled stream being adopted by a new stream in the same slot.
    cube_rx_serial = (cube_rx_serial + 1) & (UINTPTR_MAX >> 3);
    if (!cube_rx_serial) ++cube_rx_serial;
    uintptr_t token = (cube_rx_serial << 3) | slot;
    cube_rx_tokens[slot].store(token);
    return token;
}

static bool cube_rx_current(uintptr_t token)
{
    size_t slot = token & 7;
    return token && slot < MAX_STREAMS && cube_rx_tokens[slot].load() == token;
}

static void cube_rx_release(cube_rx_packet *p)
{
    cube_rx_bytes.fetch_sub(sizeof(cube_rx_packet) + p->len);
    heap_caps_free(p);
}

static void cube_rx_callback(void *ctx, int status, const uint8_t *data, size_t len, bool end)
{
    uintptr_t token = reinterpret_cast<uintptr_t>(ctx);
    if (!cube_rx_current(token)) return;
    if (!cube_rx_queue || len > SCRATCH || (len && !data)) {
        cube_rx_failed.store(true);
        return;
    }
    size_t bytes = sizeof(cube_rx_packet) + len;
    size_t previous = cube_rx_bytes.fetch_add(bytes);
    if (previous > CUBE_RX_LIMIT - bytes) {
        cube_rx_bytes.fetch_sub(bytes);
        cube_rx_failed.store(true);
        return;
    }
    auto *p = static_cast<cube_rx_packet *>(heap_caps_malloc(bytes, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT));
    if (!p) {
        cube_rx_bytes.fetch_sub(bytes);
        cube_rx_failed.store(true);
        return;
    }
    p->token = token;
    p->status = status;
    p->end = end;
    p->len = len;
    if (len) memcpy(p->data, data, len);
    if (!cube_rx_current(token)) {
        cube_rx_release(p);
    } else if (xQueueSend(cube_rx_queue, &p, 0) != pdTRUE) {
        cube_rx_release(p);
        cube_rx_failed.store(true);
    }
}

static cube_rx_packet *cube_rx_take()
{
    cube_rx_packet *p = nullptr;
    if (cube_rx_queue) xQueueReceive(cube_rx_queue, &p, 0);
    return p;
}

static void cube_rx_clear()
{
    for (auto &token : cube_rx_tokens) token.store(0);
    while (auto *p = cube_rx_take()) cube_rx_release(p);
    // An already-running callback may enqueue a stale frame after this drain.
    // Its cookie is invalid and poll drops it; never reset the byte counter.
    cube_rx_failed.store(false);
}
