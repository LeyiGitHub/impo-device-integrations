#!/usr/bin/env python3
"""Verify the actual Cube HTTP-error handlers keep chunked errors and redact bodies."""
from pathlib import Path
import argparse
import subprocess
import tempfile

p = argparse.ArgumentParser(description=__doc__)
p.add_argument("--sdk", type=Path, required=True)
sdk = p.parse_args().sdk.resolve()
src = (sdk / "esp32/components/impo/impo_chat_session.cpp").read_text()
handlers = src[src.index("static bool on_http_error("):src.index("/* Handles whatever the server sent.")]
cjson = sdk / "esp32/managed_components/espressif__cjson/cJSON"
code = r'''
#include <cassert>
#include <cctype>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include "cJSON.h"
#define CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307 1
static char logged[512];
#define ESP_LOGW(tag, ...) snprintf(logged, sizeof(logged), __VA_ARGS__)
#define strlcpy cube_test_strlcpy
static size_t strlcpy(char *d, const char *s, size_t n) { size_t z=strlen(s); if(n) {size_t t=z<n-1?z:n-1;memcpy(d,s,t);d[t]=0;}return z; }
struct Span { const uint8_t *p=nullptr;size_t n=0;const uint8_t *data()const{return p;}size_t size()const{return n;} };
using ConstByteSpan=Span;
struct ApplicationResponseView {int status=0;Span body{};bool end_body=false;};
enum class ServiceFrameKind {Response,BodyChunk,Reset};
struct Text {const char *data()const{return "reset";}size_t size()const{return 5;}};
struct DecodedServiceFrame {int64_t stream_id=1;ServiceFrameKind kind;ApplicationResponseView response{};struct {Span data{};bool end_body=false;} body_chunk;struct {Text reason;} reset;};
enum {K_CHAT, K_OTHER};
struct stream_t {int64_t id=1;int kind=K_CHAT;int status=0;char line[512]{};size_t len=0;};
static stream_t stream;static bool ended,success;
static stream_t *find_stream(int64_t id){return !ended&&id==1?&stream:nullptr;}
static bool alive(stream_t *,int64_t){return !ended;}
static void stream_data(stream_t *s,Span b){size_t n=b.n<sizeof(s->line)-s->len-1?b.n:sizeof(s->line)-s->len-1;if(n)memcpy(s->line+s->len,b.p,n);s->len+=n;}
static bool stream_end(stream_t *,bool ok){ended=true;success=ok;return true;}
'''
checks = r'''
static Span body(const char *s){return Span{reinterpret_cast<const uint8_t *>(s),strlen(s)};}
static void begin(){stream=stream_t{};ended=success=false;logged[0]=0;}
int main(){
 begin();DecodedServiceFrame f{};f.kind=ServiceFrameKind::Response;f.response.status=403;
 on_frame(f);assert(!ended);
 f.kind=ServiceFrameKind::BodyChunk;f.body_chunk.data=body("{\"error\":{\"code\":\"gadget_not_registered\"}}");f.body_chunk.end_body=true;
 on_frame(f);assert(ended&&!success);assert(strstr(logged,"HTTP 403 code=gadget_not_registered"));
 begin();f=DecodedServiceFrame{};f.kind=ServiceFrameKind::Response;f.response.status=403;f.response.end_body=true;f.response.body=body("{\"error\":\"private transcript and secret\"}");
 on_frame(f);assert(ended&&!success);assert(!strstr(logged,"private"));assert(!strstr(logged,"secret"));
 begin();f.response.body=Span{};on_frame(f);assert(ended&&!success);
 begin();f.response.status=200;f.response.body=body("{}");on_frame(f);assert(ended&&success);
}
'''
with tempfile.TemporaryDirectory(prefix="cube-http-") as tmp:
    root = Path(tmp)
    (root / "test.cpp").write_text(code + handlers + checks)
    subprocess.run(["cc", "-fsanitize=address,undefined", "-Wno-deprecated-declarations", "-I", str(cjson), "-c",
                    str(cjson / "cJSON.c"), "-o", str(root / "json.o")], check=True)
    subprocess.run(["c++", "-std=c++20", "-Wall", "-Wextra", "-Werror",
                    "-fsanitize=address,undefined", "-I", str(cjson), str(root / "test.cpp"),
                    str(root / "json.o"), "-o", str(root / "test")], check=True)
    subprocess.run([str(root / "test")], check=True)
print("Cube HTTP handlers: deferred/inline/empty errors, body redaction and success passed.")
