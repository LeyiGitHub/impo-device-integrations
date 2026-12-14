#!/usr/bin/env python3
"""Exercise real bridge code with POSIX sockets and a fake native AT boundary.

Checks opaque binary transport, failed-send non-retry, bounded RX failure,
remote close draining, slot exhaustion, invalid targets, and recovery isolation.
"""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
fakes = {
    "sdkconfig.h": "#define CONFIG_CUBE_CELLULAR 1\n#define CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307 1\n",
    "lwip/inet.h": "#include <arpa/inet.h>\n",
    "esp_heap_caps.h": "#include <cstdlib>\n#define MALLOC_CAP_SPIRAM 1\n#define MALLOC_CAP_8BIT 2\nstatic void *heap_caps_malloc(size_t n,int){return malloc(n);}\n",
    "esp_log.h": "#define ESP_LOGI(...) ((void)0)\n#define ESP_LOGW(...) ((void)0)\n#define ESP_LOGE(...) ((void)0)\n",
    "esp_timer.h": "#include <chrono>\nstatic int64_t esp_timer_get_time(){return std::chrono::duration_cast<std::chrono::microseconds>(std::chrono::steady_clock::now().time_since_epoch()).count();}\n",
    "freertos/FreeRTOS.h": "#pragma once\n#define pdPASS 1\n#define pdMS_TO_TICKS(x) (x)\nusing TaskHandle_t=void*;\n",
    "freertos/task.h": r'''
#pragma once
#include <thread>
#include <mutex>
#include <vector>
#include <cassert>
struct TaskExit{};
static std::mutex tasks_mutex;
static std::vector<std::thread> tasks;
static void vTaskDelay(int ms){std::this_thread::sleep_for(std::chrono::milliseconds(ms));}
[[noreturn]] static void vTaskDelete(void*){throw TaskExit{};}
static int xTaskCreate(void(*f)(void*),const char*,int,void *ctx,int,void*){
 std::lock_guard lock(tasks_mutex);tasks.emplace_back([=]{try{f(ctx);}catch(TaskExit&){} });return 1;
}
''',
    "at_modem.h": r'''
#pragma once
#include <functional>
#include <memory>
#include <string>
#include <atomic>
#define GPIO_NUM_12 12
#define GPIO_NUM_11 11
#define GPIO_NUM_NC -1
static std::atomic<int> fake_mode{0}, send_calls{0};
struct FakeError{std::string ToString() const{return "fake failure";}};
struct FakeResult{bool ok=true;explicit operator bool()const{return ok;}FakeError error()const{return {};}};
class Tcp{
 std::function<void(const std::string&)> stream;
 std::function<void()> disconnected;
 public:
 void OnStream(std::function<void(const std::string&)> f){stream=f;}
 void OnDisconnected(std::function<void()> f){disconnected=f;}
 FakeResult Connect(const std::string&,int){
  if(fake_mode==2)stream(std::string(32769,'X'));
  if(fake_mode==3){stream("tail1");stream("tail2");disconnected();}
  return {};
 }
 int Send(const std::string &d){++send_calls;if(fake_mode==1)return -1;stream(d);return d.size();}
 void Disconnect(){}
};
enum class NetworkStatus{Ready};
class AtModem;
struct DetectResult{
 std::unique_ptr<AtModem> value;
 explicit operator bool()const{return true;}
 std::unique_ptr<AtModem>& operator*(){return value;}
 FakeError error()const{return {};}
};
class AtModem{
 public:
 static DetectResult Detect(int,int,int,int,int){return {std::make_unique<AtModem>()};}
 void OnNetworkStateChanged(std::function<void(bool)>){}
 NetworkStatus WaitForNetworkReady(int){return NetworkStatus::Ready;}
 bool network_ready(){return true;}
 int GetCsq(){return 23;}
 std::unique_ptr<Tcp> CreateTcp(int){return std::make_unique<Tcp>();}
};
''',
}

harness = r'''
#include <cassert>
#include <vector>
#include <string>
#include <iostream>
#include <signal.h>
#include "cube_cellular.cpp"
#include "cube_cellular_url.h"
namespace net_test {
struct impo_wifi_status_t{int state;};
enum{IMPO_WIFI_CONNECTED=1};
static bool wifi_up,cell_up;
static void impo_wifi_status(impo_wifi_status_t *out){out->state=wifi_up?1:0;}
static bool bearer(){return cell_up;}
static struct Ops{bool(*network_ready)();} ops{};
static Ops *s_ops;
bool impo_wifi_connected(void);
__READINESS__
static void test(){
 wifi_up=false;s_ops=nullptr;assert(!impo_link_network_ready());
 wifi_up=true;assert(impo_link_network_ready());
 s_ops=&ops;ops.network_ready=bearer;cell_up=false;assert(!impo_link_network_ready());
 wifi_up=false;cell_up=true;assert(impo_link_network_ready());
 assert(!impo_wifi_connected());  // Cellular does not falsify the Wi-Fi state.
 ops.network_ready=nullptr;assert(!impo_link_network_ready());
}
namespace chat_test {
static bool s_connected,network_up,linked=true,req_ready=true,rx_ready=true,subscription=true;
static int subscriptions;
static struct{int64_t last_rx_us,last_ping_us,last_use_us;}s_conn;
static bool impo_link_network_ready(){return network_up;}
static bool impo_link_req_ready(){return req_ready;}
static bool impo_link_hatch_linked(){return linked;}
static bool cube_rx_init(){return rx_ready;}
static void cube_rx_clear(){}
static int64_t now_us(){return 1234;}
static bool open_subscription(){++subscriptions;return subscription;}
static void disconnect(const char*){s_connected=false;}
enum{IMPO_HATCH_REACHABLE};
static void impo_hatch_report(int,const char*){}
__CHAT_CONNECT__
static void test(){
 network_up=true;assert(ensure_connected());assert(s_connected && subscriptions==1);
 req_ready=false;assert(!ensure_connected());assert(subscriptions==1);
 req_ready=true;s_connected=false;network_up=false;assert(!ensure_connected());assert(subscriptions==1);
 network_up=true;rx_ready=false;assert(!ensure_connected());
 rx_ready=true;subscription=false;assert(!ensure_connected());assert(!s_connected && subscriptions==2);
}
}
}
static void empty_slots(){
 for(int i=0;i<5000;++i){
  bool any=false;{std::lock_guard lock(slots_mutex);for(auto *b:slots)any|=b!=nullptr;}
  if(!any)return;vTaskDelay(1);
 }assert(!"bridge cleanup timed out");
}
static int dial(int p){
 int fd=socket(AF_INET,SOCK_STREAM,0);assert(fd>=0);
 sockaddr_in a{};a.sin_family=AF_INET;a.sin_addr.s_addr=htonl(INADDR_LOOPBACK);a.sin_port=htons(p);
 assert(connect(fd,(sockaddr*)&a,sizeof(a))==0);
 timeval t{3,0};setsockopt(fd,SOL_SOCKET,SO_RCVTIMEO,&t,sizeof(t));return fd;
}
static std::string read_exact(int fd,size_t n){
 std::string s;char b[4096];
 while(s.size()<n){auto r=recv(fd,b,std::min(n-s.size(),sizeof(b)),0);assert(r>0);s.append(b,r);}return s;
}
int main(){
 signal(SIGPIPE,SIG_IGN);  // ESP lwIP has no POSIX SIGPIPE delivery.
 net_test::test();
 net_test::chat_test::test();
 char h[254],p[512];
 assert(cube_cellular_parse_url("https://gadgets.impo.ai/fetch_vms?x=1",h,sizeof(h),p,sizeof(p)));
 assert(std::string(h)=="gadgets.impo.ai" && std::string(p)=="/fetch_vms?x=1");
 assert(cube_cellular_parse_url("https://gadgets.impo.ai:443?x=1",h,sizeof(h),p,sizeof(p)) && std::string(p)=="/?x=1");
 assert(cube_cellular_parse_url("https://gadgets.impo.ai",h,sizeof(h),p,sizeof(p)) && std::string(p)=="/");
 for(auto u:{"http://x/","https://x:80/","https://user@x/","https://x/\r\nHost: bad","https://x/#a","https://x%0d/","https://[::1]/","https:///","https://x:443evil/"})
  assert(!cube_cellular_parse_url(u,h,sizeof(h),p,sizeof(p)));
 assert(!cube_cellular_parse_url("https://abc/",h,3,p,sizeof(p)));
 assert(!cube_cellular_parse_url("https://abc/long",h,sizeof(h),p,3));
 assert(cube_cellular_proxy_open("gadgets.impo.ai",443)<0);
 modem=std::make_unique<AtModem>();ready=true;
 for(auto host:{"x\rAT+bad","x\"bad","x,1","","https://x"})assert(cube_cellular_proxy_open(host,443)<0);
 assert(cube_cellular_proxy_open("x",80)<0);
 // Binary ciphertext including zero bytes crosses byte-for-byte.
 int port=cube_cellular_proxy_open("gadgets.impo.ai",443);assert(port>0);int fd=dial(port);
 std::string data(27000,'\0');for(size_t i=0;i<data.size();++i)data[i]=char(i*17);
 size_t offset=0;while(offset<data.size()){ssize_t n=send(fd,data.data()+offset,data.size()-offset,0);assert(n>0);offset+=n;}
 assert(read_exact(fd,data.size())==data);close(fd);empty_slots();
 // Unknown accepted send is closed and is never retried by the bridge.
 fake_mode=1;send_calls=0;port=cube_cellular_proxy_open("gadgets.impo.ai",443);fd=dial(port);
 assert(send(fd,"only once",9,0)==9);char b[64];assert(recv(fd,b,sizeof(b),0)<=0);close(fd);empty_slots();assert(send_calls==1);
 // Oversized native RX fails closed, then a new generation stays isolated.
 fake_mode=2;port=cube_cellular_proxy_open("gadgets.impo.ai",443);fd=dial(port);
 assert(recv(fd,b,sizeof(b),0)<=0);close(fd);empty_slots();
 fake_mode=3;port=cube_cellular_proxy_open("gadgets.impo.ai",443);fd=dial(port);
 assert(read_exact(fd,10)=="tail1tail2");assert(recv(fd,b,sizeof(b),0)==0);close(fd);empty_slots();
 fake_mode=0;std::vector<int> ports;
 for(int i=0;i<4;++i){port=cube_cellular_proxy_open("gadgets.impo.ai",443);assert(port>0);ports.push_back(port);}
 assert(cube_cellular_proxy_open("gadgets.impo.ai",443)<0);
 for(int p:ports){fd=dial(p);close(fd);}empty_slots();
 port=cube_cellular_proxy_open("gadgets.impo.ai",443);fd=dial(port);
 assert(send(fd,"fresh",5,0)==5 && read_exact(fd,5)=="fresh");close(fd);empty_slots();
 for(auto &t:tasks)t.join();modem.reset();
 std::cout<<"cellular transport boundary tests passed\n";
}
'''

with tempfile.TemporaryDirectory() as d:
    temp = Path(d)
    for name, text in fakes.items():
        p = temp / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
    source = temp / "test.cpp"
    link = (here.parents[2] / ".impo-devices/xiaozhi/impo-gadget-sdk-cellular/esp32/components/impo/impo_link.c").read_text()
    readiness = link[link.index("bool impo_link_network_ready(void)"):link.index("void impo_wifi_power(")]
    chat = (here.parents[2] / ".impo-devices/xiaozhi/impo-gadget-sdk-cellular/esp32/components/impo/impo_chat_session.cpp").read_text()
    start = chat.index("static bool ensure_connected(void)")
    connect = chat[start:chat.index("#endif", start)] + "#endif\n}\n"
    source.write_text(harness.replace("__READINESS__", readiness).replace("__CHAT_CONNECT__", connect))
    target = temp / "test"
    subprocess.run(["c++", "-std=c++20", "-pthread", "-g", "-O1",
                    "-fsanitize=address,undefined", "-fno-omit-frame-pointer",
                    "-I", str(temp), "-I", str(here), str(source), "-o", str(target)], check=True)
    subprocess.run([str(target)], check=True, timeout=45)
