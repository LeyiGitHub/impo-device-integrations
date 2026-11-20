// Cube-only incremental WebSocket RX. A partial audio frame must not hold the
// registered Link task while microphone uploads and cancellation wait for TX.
#pragma once

#include <cstddef>
#include <cstdint>

enum class cube_ws_status { pending, data, ping, pong, closed, error, oversize };
struct cube_ws_result { cube_ws_status status; size_t len; };

struct cube_ws_reader {
    uint8_t header[14]{};
    size_t header_have = 0, header_need = 2;
    size_t payload_have = 0, payload_len = 0;
    bool active = false, header_done = false;
    int64_t deadline_us = 0;
};

static constexpr int CUBE_WS_AGAIN = -2;
static constexpr int64_t CUBE_WS_DEADLINE_US = 15000000;

// read() is nonblocking: positive byte count, 0 for EOF, CUBE_WS_AGAIN for
// either TLS WANT condition, or -1 for failure. No wait, retry or allocation.
// out must remain the same dedicated RX buffer until a frame is complete.
template<class Read>
static cube_ws_result cube_ws_poll(cube_ws_reader &r, uint8_t *out, size_t cap,
                                   int64_t now_us, Read read)
{
    if (r.active && now_us >= r.deadline_us) return {cube_ws_status::error, 0};
    size_t budget = 8192;
    for (unsigned calls = 0; calls < 8 && budget; ++calls) {
        if (!r.header_done && r.header_have >= 2) {
            const uint8_t length = r.header[1] & 127;
            const size_t extended = length == 126 ? 2 : length == 127 ? 8 : 0;
            r.header_need = 2 + extended + ((r.header[1] & 128) ? 4 : 0);
            if (r.header_have == r.header_need) {
                uint64_t n = length;
                if (extended) {
                    n = 0;
                    for (size_t i = 0; i < extended; ++i) n = (n << 8) | r.header[2 + i];
                }
                // No extensions were negotiated. Control frames cannot be
                // fragmented or longer than 125 bytes (RFC 6455 section 5.5).
                if ((r.header[0] & 0x70) || (extended == 8 && (r.header[2] & 128)))
                    return {cube_ws_status::error, 0};
                if ((r.header[0] & 15) >= 8 && (!(r.header[0] & 128) || n > 125))
                    return {cube_ws_status::error, 0};
                if (n > cap) return {cube_ws_status::oversize, 0};
                r.payload_len = static_cast<size_t>(n);
                r.header_done = true;
            }
        }
        if (r.header_done && r.payload_have == r.payload_len) {
            const size_t len = r.payload_len;
            if (r.header[1] & 128) {
                const uint8_t *mask = r.header + r.header_need - 4;
                for (size_t i = 0; i < len; ++i) out[i] ^= mask[i & 3];
            }
            const uint8_t opcode = r.header[0] & 15;
            r = cube_ws_reader{};
            if (opcode == 8) return {cube_ws_status::closed, 0};
            if (opcode == 9) return {cube_ws_status::ping, len};
            if (opcode == 10) return {cube_ws_status::pong, len};
            return {cube_ws_status::data, len};
        }
        uint8_t *dst = r.header_done ? out + r.payload_have : r.header + r.header_have;
        size_t room = r.header_done ? r.payload_len - r.payload_have : r.header_need - r.header_have;
        if (room > 4096) room = 4096;
        if (room > budget) room = budget;
        const auto n = read(dst, room);
        if (n == CUBE_WS_AGAIN) return {cube_ws_status::pending, 0};
        if (n == 0) return {cube_ws_status::closed, 0};
        if (n < 0 || static_cast<size_t>(n) > room) return {cube_ws_status::error, 0};
        if (!r.active) {
            r.active = true;
            r.deadline_us = now_us + CUBE_WS_DEADLINE_US;
        }
        if (r.header_done) r.payload_have += static_cast<size_t>(n);
        else r.header_have += static_cast<size_t>(n);
        budget -= static_cast<size_t>(n);
    }
    return {cube_ws_status::pending, 0};
}
