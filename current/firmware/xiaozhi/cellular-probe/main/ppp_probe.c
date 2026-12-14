/* Bounded PPP negotiation test. Reuses the module's existing context 1/APN.
 * Reference: pinned IDF6.0.1 examples/common_components/protocol_examples_common/ppp_connect.c.
 * No application credentials or side-effect requests are sent.
 */
#include <stdio.h>
#include <assert.h>
#include <stdbool.h>
#include <string.h>
#include <errno.h>
#include <fcntl.h>
#include <unistd.h>
#include <sys/socket.h>
#include <netdb.h>
#include "esp_event.h"
#include "esp_netif.h"
#include "esp_netif_defaults.h"
#include "esp_netif_ppp.h"
#include "esp_timer.h"
#include "driver/uart.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "freertos/event_groups.h"

static esp_netif_t *netif;
static EventGroupHandle_t events;
static TaskHandle_t rx_task;

static esp_err_t transmit(void *handle, void *data, size_t n) {
    return uart_write_bytes(UART_NUM_1, data, n) == n ? ESP_OK : ESP_FAIL;
}
static void on_ip(void *arg, esp_event_base_t base, int32_t id, void *data) {
    if (id == IP_EVENT_PPP_GOT_IP) {
        ip_event_got_ip_t *e = data;
        if (e->esp_netif != netif) return;
        printf("@cell {\"ppp_got_ip\":true}\n");fflush(stdout);
        xEventGroupSetBits(events, BIT0);
    } else if (id == IP_EVENT_PPP_LOST_IP) {
        printf("@cell {\"ppp_lost_ip\":true}\n");fflush(stdout);
    }
}
static void on_ppp(void *arg, esp_event_base_t base, int32_t id, void *data) {
    printf("@cell {\"ppp_event\":%ld}\n", (long)id);fflush(stdout);
}
static void receive(void *arg) {
    uint8_t buf[1024];
    for (;;) {
        int n = uart_read_bytes(UART_NUM_1, buf, sizeof(buf), pdMS_TO_TICKS(30));
        if (n > 0) esp_netif_receive(netif, buf, n, NULL);
    }
}
/* 1: CONNECT; 0: explicit rejection; -1: unknown/time-out (never re-dial). */
static int data_command(const char *cmd) {
    uart_flush_input(UART_NUM_1);
    if (uart_write_bytes(UART_NUM_1, cmd, strlen(cmd)) != strlen(cmd)) return false;
    int64_t end = esp_timer_get_time()+10000000;
    char line[128];size_t n=0, received=0;
    while (esp_timer_get_time()<end) {
        uint8_t c;
        if (uart_read_bytes(UART_NUM_1,&c,1,pdMS_TO_TICKS(30))!=1) continue;
        received++;
        if (c=='\r') continue;
        if (c=='\n') {
            line[n]=0;
            if (!strncmp(line,"CONNECT",7)) return 1;
            if (!strcmp(line,"ERROR") || !strncmp(line,"+CME ERROR:",11) || !strcmp(line,"NO CARRIER")) {
                int code=-1;sscanf(line,"+CME ERROR: %d",&code);
                printf("@cell {\"ppp_data_mode_refused\":true,\"cme_code\":%d,\"no_carrier\":%s}\n",code,!strcmp(line,"NO CARRIER")?"true":"false");fflush(stdout);return 0;
            }
            n=0;
        } else if (n+1<sizeof(line)) {
            line[n++]=c;
            /* Some AT firmwares return CONNECT without a line terminator. */
            if (n==7 && !memcmp(line,"CONNECT",7)) return 1;
        }
    }
    printf("@cell {\"ppp_data_mode_response_bytes\":%u}\n",(unsigned)received);fflush(stdout);
    return -1;
}
static void tcp_test(void) {
    struct addrinfo hints={.ai_family=AF_INET,.ai_socktype=SOCK_STREAM}, *res=NULL;
    int err=getaddrinfo("gadgets.impo.ai","443",&hints,&res);
    printf("@cell {\"ppp_dns\":%s,\"dns_error\":%d}\n",err==0?"true":"false",err);fflush(stdout);
    if (err || !res) return;
    int fd=socket(res->ai_family,res->ai_socktype,res->ai_protocol);
    if(fd<0) {freeaddrinfo(res);return;}
    fcntl(fd,F_SETFL,O_NONBLOCK);
    int rc=connect(fd,res->ai_addr,res->ai_addrlen), error=errno;
    if(rc<0 && error==EINPROGRESS) {
        fd_set set;FD_ZERO(&set);FD_SET(fd,&set);struct timeval timeout={.tv_sec=15};
        rc=select(fd+1,NULL,&set,NULL,&timeout);
        if(rc>0) {socklen_t n=sizeof(error);if(getsockopt(fd,SOL_SOCKET,SO_ERROR,&error,&n)<0)error=errno;}
        else error=rc==0?ETIMEDOUT:errno;
    } else if(rc==0) error=0;
    printf("@cell {\"ppp_impo_tcp443\":%s,\"socket_error\":%d}\n",error==0?"true":"false",error);fflush(stdout);
    close(fd);freeaddrinfo(res);
}
void run_ppp_probe(bool resume) {
    if(!resume) {
        int result=data_command("AT+CGDATA=\"PPP\",1\r\n");
        if(result==0) {
            printf("@cell {\"ppp_dial_variant\":\"ATD-star99\"}\n");fflush(stdout);
            result=data_command("ATD*99#\r\n");
        }
        if(result!=1) {printf("@cell {\"ppp_connect_response\":false}\n");fflush(stdout);return;}
    }
    printf("@cell {\"ppp_connect_response\":%s,\"resume_data_mode_probe\":%s}\n",resume?"false":"true",resume?"true":"false");fflush(stdout);
    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    events=xEventGroupCreate();
    esp_netif_config_t cfg=ESP_NETIF_DEFAULT_PPP();
    netif=esp_netif_new(&cfg);
    assert(events && netif);
    esp_netif_driver_ifconfig_t driver={.handle=(void*)1,.transmit=transmit};
    ESP_ERROR_CHECK(esp_netif_set_driver_config(netif,&driver));
    ESP_ERROR_CHECK(esp_event_handler_register(IP_EVENT,ESP_EVENT_ANY_ID,on_ip,NULL));
    ESP_ERROR_CHECK(esp_event_handler_register(NETIF_PPP_STATUS,ESP_EVENT_ANY_ID,on_ppp,NULL));
    esp_netif_ppp_config_t ppp={.ppp_phase_event_enabled=true,.ppp_error_event_enabled=true};
    ESP_ERROR_CHECK(esp_netif_ppp_set_params(netif,&ppp));
    assert(xTaskCreate(receive,"cell_rx",3072,NULL,8,&rx_task)==pdPASS);
    esp_netif_action_start(netif,0,0,NULL);
    esp_netif_action_connected(netif,0,0,NULL);
    if(xEventGroupWaitBits(events,BIT0,pdFALSE,pdFALSE,pdMS_TO_TICKS(30000))&BIT0) tcp_test();
    else {printf("@cell {\"ppp_negotiation_timeout\":true}\n");fflush(stdout);}
    esp_netif_action_stop(netif,0,0,NULL);
    /* Let PPP send its LCP termination before the module returns to AT. */
    vTaskDelay(pdMS_TO_TICKS(3000));
    vTaskDelete(rx_task);
}
