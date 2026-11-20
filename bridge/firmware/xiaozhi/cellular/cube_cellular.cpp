/* Cube-only cellular transport. All TLS/HTTP/Noise stay in official SDK.
 * The loopback bridge forwards ciphertext over ML307 native raw TCP. It never
 * logs/decrypts payloads, runs on the ESP (not Mac), and retries no app input.
 * Modem API pinned to 78/esp-ml307@39638f2a (3.8.1).
 */
#include "sdkconfig.h"
#include "cube_cellular.h"
#if CONFIG_CUBE_CELLULAR
#include <algorithm>
#include <array>
#include <atomic>
#include <cerrno>
#include <cstring>
#include <memory>
#include <mutex>
#include <string>
#include <sys/socket.h>
#include <fcntl.h>
#include <unistd.h>
#include "lwip/inet.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "at_modem.h"

namespace {
constexpr size_t kSlots=4, kRxBytes=32768;
constexpr char kTag[]="cube.cellular";
std::unique_ptr<AtModem> modem;
std::atomic<bool> ready{false}, started{false};
std::atomic<int> csq{-1};
std::mutex slots_mutex;
struct Bridge {
    unsigned id=0;
    int listener=-1, client=-1, local_port=0, remote_port=443;
    std::string host;
    std::unique_ptr<Tcp> tcp;
    uint8_t *rx=nullptr;
    size_t begin=0, count=0;
    std::mutex mutex;
    std::atomic<bool> closed{false}, failed{false};
    std::atomic<size_t> received{0}, sent{0};
};
std::array<Bridge*,kSlots> slots{};

void end_all() {
    std::lock_guard lock(slots_mutex);
    for(auto *b:slots)if(b)b->failed.store(true);
}
void dispose(Bridge *b) {
    /* Stop callbacks before freeing their captured bridge. Vendor destructor
     * unregisters its URC callback synchronously under the AT parser lock. */
    if(b->client>=0) {shutdown(b->client,SHUT_RDWR);close(b->client);}
    if(b->listener>=0)close(b->listener);
    if(b->tcp) {b->tcp->Disconnect();b->tcp.reset();}
    {
        std::lock_guard lock(slots_mutex);
        if(slots[b->id]==b)slots[b->id]=nullptr;
    }
    ESP_LOGI(kTag,"bridge closed slot=%u tx=%u rx=%u failed=%d",b->id,
             (unsigned)b->sent.load(),(unsigned)b->received.load(),b->failed.load());
    free(b->rx);delete b;
}

void bridge_task(void *arg) {
    auto *b=static_cast<Bridge*>(arg);
    int64_t accept_deadline=esp_timer_get_time()+20000000;
    while(!b->failed.load() && esp_timer_get_time()<accept_deadline) {
        fd_set rd;FD_ZERO(&rd);FD_SET(b->listener,&rd);
        timeval wait{0,200000};
        int r=select(b->listener+1,&rd,nullptr,nullptr,&wait);
        if(r<0) {b->failed=true;break;}
        if(r>0) {b->client=accept(b->listener,nullptr,nullptr);break;}
    }
    if(b->client<0 || b->failed.load()) {dispose(b);vTaskDelete(nullptr);return;}
    close(b->listener);b->listener=-1;
    fcntl(b->client,F_SETFL,O_NONBLOCK);
    b->tcp=modem->CreateTcp((int)b->id);
    b->tcp->OnStream([b](const std::string &data) {
        std::lock_guard lock(b->mutex);
        if(b->failed.load() || b->closed.load())return;
        if(data.size()>kRxBytes-b->count) {b->failed=true;return;}
        size_t end=(b->begin+b->count)%kRxBytes;
        size_t first=std::min(data.size(),kRxBytes-end);
        memcpy(b->rx+end,data.data(),first);
        memcpy(b->rx,data.data()+first,data.size()-first);
        b->count+=data.size();b->received+=data.size();
    });
    b->tcp->OnDisconnected([b] {b->closed=true;});
    auto result=b->tcp->Connect(b->host,b->remote_port);
    if(!result) {
        ESP_LOGW(kTag,"native connect failed slot=%u: %s",b->id,result.error().ToString().c_str());
        b->failed=true;
    } else ESP_LOGI(kTag,"native connected slot=%u",b->id);
    std::array<uint8_t,1460> tx{};
    int64_t last_progress=esp_timer_get_time();
    while(!b->failed.load()) {
        bool did=false;
        // Pull only one bounded chunk per pass, giving RX room between sends.
        ssize_t n=recv(b->client,tx.data(),tx.size(),MSG_DONTWAIT);
        if(n>0) {
            // Failed/unknown sends close this stream. Never retry its bytes.
            if(b->tcp->Send(std::string((char*)tx.data(),n))!=n) {b->failed=true;break;}
            b->sent+=(size_t)n;did=true;
        } else if(n==0) break;
        else if(errno!=EWOULDBLOCK && errno!=EAGAIN && errno!=EINTR) {b->failed=true;break;}
        bool pending=false;
        {
            std::lock_guard lock(b->mutex);
            if(b->count) {
                size_t count=std::min(b->count,kRxBytes-b->begin);
                ssize_t sent=send(b->client,b->rx+b->begin,count,MSG_DONTWAIT);
                if(sent>0) {b->begin=(b->begin+sent)%kRxBytes;b->count-=sent;did=true;}
                else if(sent<0 && errno!=EWOULDBLOCK && errno!=EAGAIN && errno!=EINTR)b->failed=true;
            }
            pending=b->count!=0;
        }
        if(b->closed.load() && !pending)break;
        if(did)last_progress=esp_timer_get_time();
        // Bound a stalled local consumer without timing out healthy idle WS.
        if(pending && esp_timer_get_time()-last_progress>30000000) {b->failed=true;break;}
        if(!did)vTaskDelay(pdMS_TO_TICKS(2));
    }
    dispose(b);vTaskDelete(nullptr);
}

void modem_task(void *) {
    auto found=AtModem::Detect(GPIO_NUM_12,GPIO_NUM_11,GPIO_NUM_NC,921600,10000);
    if(!found) {
        ESP_LOGE(kTag,"module detection failed: %s",found.error().ToString().c_str());
        vTaskDelete(nullptr);return;
    }
    modem=std::move(*found);
    modem->OnNetworkStateChanged([](bool on) {
        ready.store(on);
        if(!on)end_all();
        ESP_LOGI(kTag,"cellular registration ready=%d",on);
    });
    for(;;) {
        auto state=modem->WaitForNetworkReady(30000);
        bool up=state==NetworkStatus::Ready && modem->network_ready();
        ready.store(up);
        if(up) {
            csq.store(modem->GetCsq());
            ESP_LOGI(kTag,"cellular data ready csq=%d",csq.load());
            // Keep AT status reads out of the audio data path.
            do {vTaskDelay(pdMS_TO_TICKS(5000));}while(ready.load() && modem->network_ready());
        } else {
            end_all();ESP_LOGW(kTag,"cellular not ready state=%d",(int)state);
            vTaskDelay(pdMS_TO_TICKS(10000));
        }
    }
}
}

extern "C" void cube_cellular_start(void) {
    if(started.exchange(true))return;
    if(xTaskCreate(modem_task,"cell_modem",6144,nullptr,5,nullptr)!=pdPASS)
        ESP_LOGE(kTag,"cannot start modem task");
}
extern "C" bool cube_cellular_ready(void) {return ready.load();}
extern "C" int cube_cellular_csq(void) {return csq.load();}
extern "C" int cube_cellular_proxy_open(const char *host,int port) {
    if(!ready.load() || !host || !host[0] || strlen(host)>253 || port!=443)return -1;
    // Host goes into an AT command. Accept DNS names only, never AT delimiters
    // or an arbitrary address string. TLS checks this same original hostname.
    for(const char *p=host;*p;++p)
        if(!((*p>='a'&&*p<='z')||(*p>='A'&&*p<='Z')||(*p>='0'&&*p<='9')||*p=='.'||*p=='-'))return -1;
    auto b=std::make_unique<Bridge>();b->host=host;b->remote_port=port;
    b->rx=(uint8_t*)heap_caps_malloc(kRxBytes,MALLOC_CAP_SPIRAM|MALLOC_CAP_8BIT);
    if(!b->rx)return -1;
    b->listener=socket(AF_INET,SOCK_STREAM,0);
    if(b->listener<0) {free(b->rx);return -1;}
    sockaddr_in address{};address.sin_family=AF_INET;address.sin_addr.s_addr=htonl(INADDR_LOOPBACK);
    if(bind(b->listener,(sockaddr*)&address,sizeof(address)) || listen(b->listener,1)) {
        close(b->listener);free(b->rx);return -1;
    }
    socklen_t length=sizeof(address);
    if(getsockname(b->listener,(sockaddr*)&address,&length)) {close(b->listener);free(b->rx);return -1;}
    b->local_port=ntohs(address.sin_port);
    std::lock_guard lock(slots_mutex);
    unsigned id=0;while(id<kSlots && slots[id])++id;
    if(id==kSlots) {close(b->listener);free(b->rx);return -1;}
    b->id=id;auto *raw=b.release();slots[id]=raw;
    int local_port=raw->local_port;
    if(xTaskCreate(bridge_task,"cell_bridge",6144,raw,6,nullptr)!=pdPASS) {
        slots[id]=nullptr;close(raw->listener);free(raw->rx);delete raw;return -1;
    }
    return local_port;
}
#endif
