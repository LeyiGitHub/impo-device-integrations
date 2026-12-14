#!/usr/bin/env python3
"""Exercise the actual cross-task bridge: ownership, stale callbacks, bounded failure."""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
harness = r'''
#include <atomic>
#include <cassert>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <mutex>
#include <thread>
#define MAX_STREAMS 6
#define SCRATCH (64 * 1024)
#define MALLOC_CAP_SPIRAM 1
#define MALLOC_CAP_8BIT 2
#define pdTRUE 1
struct Q { std::mutex mutex; std::deque<void *> items; size_t cap; };
using QueueHandle_t = Q *;
static bool alloc_fail;
static QueueHandle_t xQueueCreateWithCaps(size_t n, size_t, int) { auto *q = new Q; q->cap=n; return q; }
static int xQueueSend(Q *q, void *p, int) {
    std::lock_guard<std::mutex> lock(q->mutex);
    if (q->items.size() == q->cap) return 0;
    q->items.push_back(*static_cast<void **>(p)); return 1;
}
static int xQueueReceive(Q *q, void *p, int) {
    std::lock_guard<std::mutex> lock(q->mutex);
    if (q->items.empty()) return 0;
    *static_cast<void **>(p) = q->items.front(); q->items.pop_front(); return 1;
}
static void *heap_caps_malloc(size_t n, int) { return alloc_fail ? nullptr : malloc(n); }
static void heap_caps_free(void *p) { free(p); }
#include "cube_link_rx.h"
int main() {
    assert(cube_rx_init());
    auto a=cube_rx_activate(0);
    uint8_t source[]={1,2,3,4};
    cube_rx_callback((void*)a,200,source,4,false);
    source[0]=99;
    auto *p=cube_rx_take(); assert(p && p->data[0]==1 && p->status==200 && !p->end);
    cube_rx_release(p); assert(cube_rx_bytes==0);
    cube_rx_callback((void*)a,0,source,4,true);
    auto b=cube_rx_activate(0); assert(a!=b);
    p=cube_rx_take(); assert(!cube_rx_current(p->token)); cube_rx_release(p);
    cube_rx_callback((void*)a,200,source,4,true); assert(!cube_rx_take());
    cube_rx_callback((void*)b,-1,nullptr,0,true);
    p=cube_rx_take(); assert(p->status==-1 && p->end); cube_rx_release(p);
    alloc_fail=true; cube_rx_callback((void*)b,0,source,4,false);
    assert(cube_rx_failed && cube_rx_bytes==0); alloc_fail=false; cube_rx_clear();
    b=cube_rx_activate(1);
    for(int i=0;i<129;++i) cube_rx_callback((void*)b,0,nullptr,0,false);
    assert(cube_rx_failed); cube_rx_clear(); assert(cube_rx_bytes==0);
    b=cube_rx_activate(2); uint8_t big[SCRATCH]{};
    for(int i=0;i<17;++i) cube_rx_callback((void*)b,0,big,sizeof(big),false);
    assert(cube_rx_failed && cube_rx_bytes<=CUBE_RX_LIMIT); cube_rx_clear(); assert(cube_rx_bytes==0);
    b=cube_rx_activate(3); cube_rx_callback((void*)b,0,nullptr,SCRATCH+1,false);
    assert(cube_rx_failed && cube_rx_bytes==0); cube_rx_clear();
    // Cancellation concurrently with callback: stale packets may be queued,
    // but never match a reused slot; allocation accounting survives draining.
    b=cube_rx_activate(4);
    std::thread producer([&]{ for(int i=0;i<20000;++i) cube_rx_callback((void*)b,0,source,4,false); });
    for(int i=0;i<500;++i) { cube_rx_clear(); auto c=cube_rx_activate(4); assert(c!=b); }
    producer.join(); cube_rx_clear(); assert(cube_rx_bytes==0 && !cube_rx_take());
    delete cube_rx_queue;
}
'''
with tempfile.TemporaryDirectory(prefix="cube-link-rx-") as d:
    p = Path(d)
    (p / "test.cpp").write_text(harness)
    subprocess.run(["c++", "-std=c++17", "-pthread", "-Wall", "-Wextra", "-Werror",
                    "-fsanitize=address,undefined", "-I", str(here), str(p / "test.cpp"),
                    "-o", str(p / "test")], check=True)
    subprocess.run([str(p / "test")], check=True)
print("Registered-Link RX: copy ownership, stale generation, cancel race, disconnect, OOM and bounded overflow passed.")
