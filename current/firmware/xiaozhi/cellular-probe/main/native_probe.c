/* ML307 native socket reachability only: no TLS/auth/Impo requests or payload.
 * AT syntax reference: 78/esp-ml307@39638f2a, src/ml307/ml307_tcp.cc.
 * Opens an initially unused socket and closes only that owned socket.
 */
#include <stdbool.h>
#include <stdio.h>
#include <string.h>
#include <stdint.h>
#include <stdlib.h>
#include "driver/uart.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"

void run_tls_probe(int id);
static uint8_t received[8192];
static char response_line[8192];
static size_t rx_start,rx_size;
static bool broken;
static int active_id;
static int hex_value(char c) {
    if(c>='0' && c<='9')return c-'0';
    if(c>='a' && c<='f')return c-'a'+10;
    if(c>='A' && c<='F')return c-'A'+10;
    return -1;
}
static void accept_data(const char *line) {
    int id=-1, count=-1, offset=0;
    if(sscanf(line,"+MIPURC: \"rtcp\",%d,%d,%n",&id,&count,&offset)!=2 || offset<=0 || id!=active_id)return;
    const char *hex=line+offset;
    if(*hex=='\"')hex++;
    if(count<0 || count>sizeof(received)-rx_size || strlen(hex)<(size_t)count*2) {broken=true;return;}
    for(int i=0;i<count;++i)if(hex_value(hex[2*i])<0 || hex_value(hex[2*i+1])<0) {broken=true;return;}
    for(int i=0;i<count;++i)received[(rx_start+rx_size++)%sizeof(received)]=(hex_value(hex[2*i])<<4)|hex_value(hex[2*i+1]);
}
static bool read_line(char *line,size_t capacity,int64_t deadline) {
    size_t n=0;bool overflow=false;
    while(esp_timer_get_time()<deadline) {
        uint8_t c;
        if(uart_read_bytes(UART_NUM_1,&c,1,pdMS_TO_TICKS(20))!=1)continue;
        if(c=='\r')continue;
        if(c=='\n') {
            line[n]=0;
            if(!overflow && n) {accept_data(line);return true;}
            if(overflow)broken=true;
            n=0;overflow=false;
        } else if(n+1<capacity)line[n++]=c;
        else overflow=true;
    }
    if(n)broken=true; /* Do not silently discard a partial modem frame. */
    return false;
}
int native_send(const uint8_t *data,size_t n) {
    static const char hex[]="0123456789abcdef";
    size_t sent=0;char cmd[1536];char *response=response_line;
    while(sent<n) {
        size_t chunk=n-sent;if(chunk>730)chunk=730;
        int prefix=snprintf(cmd,sizeof(cmd),"AT+MIPSEND=%d,%u,",active_id,(unsigned)chunk);
        for(size_t i=0;i<chunk;++i) {cmd[prefix+2*i]=hex[data[sent+i]>>4];cmd[prefix+2*i+1]=hex[data[sent+i]&15];}
        size_t length=prefix+chunk*2;cmd[length++]='\r';cmd[length++]='\n';
        if(uart_write_bytes(UART_NUM_1,cmd,length)!=length) {broken=true;return -1;}
        int64_t end=esp_timer_get_time()+10000000;bool ack=false;
        while(!broken && read_line(response,sizeof(response_line),end)) {
            int id=-1,count=-1;
            if(sscanf(response,"+MIPSEND: %d,%d",&id,&count)==2 && id==active_id) {
                ack=count==(int)chunk;
                if(!ack) {printf("@cell {\"native_send_ack\":%d,\"expected_bytes\":%u}\n",count,(unsigned)chunk);fflush(stdout);}
                break;
            }
            if(!strcmp(response,"ERROR") || !strncmp(response,"+CME ERROR:",11))break;
        }
        if(!ack || broken) {broken=true;return -1;}
        sent+=chunk;
    }
    return sent;
}
int native_recv(uint8_t *data,size_t n) {
    char *line=response_line;
    int64_t end=esp_timer_get_time()+10000000;
    while(!rx_size && !broken && read_line(line,sizeof(response_line),end)) {
        if(strstr(line,"+MIPURC:") && strstr(line,"disconn"))broken=true;
    }
    if(broken)return -1;
    if(!rx_size)return 0; /* Temporary no-data; TLS adapter maps to WANT_READ. */
    if(n>rx_size)n=rx_size;
    for(size_t i=0;i<n;++i)data[i]=received[(rx_start+i)%sizeof(received)];
    rx_start=(rx_start+n)%sizeof(received);rx_size-=n;
    return n;
}

enum kind { TERMINAL, STATE, OPEN };
static int command(const char *cmd, enum kind kind, int socket_id) {
    char wire[192];int size=snprintf(wire,sizeof(wire),"%s\r\n",cmd);
    if(size<=0 || size>=sizeof(wire))return -1;
    if(uart_write_bytes(UART_NUM_1,wire,size)!=size)return -1;
    char line[256];size_t n=0;bool overflow=false,initial=false;
    int64_t end=esp_timer_get_time()+(kind==OPEN?20000000:3000000);
    while(esp_timer_get_time()<end) {
        uint8_t c;
        if(uart_read_bytes(UART_NUM_1,&c,1,pdMS_TO_TICKS(30))!=1)continue;
        if(c=='\r')continue;
        if(c=='\n') {
            line[n]=0;
            if(!overflow) {
                if(!strcmp(line,"ERROR") || !strncmp(line,"+CME ERROR:",11))return 0;
                if(kind==STATE && !strncmp(line,"+MIPSTATE:",10)) {
                    int id=-1;
                    if(sscanf(line,"+MIPSTATE: %d",&id)==1 && id==socket_id && strstr(line,"INITIAL")) initial=true;
                }
                if(kind==OPEN && !strncmp(line,"+MIPOPEN:",9)) {
                    int id=-1,error=-1;
                    if(sscanf(line,"+MIPOPEN: %d,%d",&id,&error)==2 && id==socket_id) {
                        printf("@cell {\"native_open_error\":%d}\n",error);fflush(stdout);
                        return error==0?1:0;
                    }
                }
                if(!strcmp(line,"OK") && kind!=OPEN)return kind==STATE?(initial?1:0):1;
            }
            n=0;overflow=false;
        } else if(c>=32 && c<127) {
            if(n+1<sizeof(line))line[n++]=c;
            else overflow=true;
        }
    }
    return -1;
}
void run_native_probe(void) {
    char cmd[160];int id=-1;
    for(int i=0;i<6;++i) {
        snprintf(cmd,sizeof(cmd),"AT+MIPSTATE=%d",i);
        if(command(cmd,STATE,i)==1) {id=i;break;}
    }
    if(id<0) {printf("@cell {\"native_unused_socket\":false}\n");fflush(stdout);return;}
    printf("@cell {\"native_unused_socket\":true,\"socket_id\":%d}\n",id);fflush(stdout);
    snprintf(cmd,sizeof(cmd),"AT+MIPCFG=\"ssl\",%d,0,0",id);
    if(command(cmd,TERMINAL,id)!=1) {printf("@cell {\"native_config_ok\":false}\n");fflush(stdout);return;}
    snprintf(cmd,sizeof(cmd),"AT+MIPCFG=\"encoding\",%d,1,1",id);
    if(command(cmd,TERMINAL,id)!=1) {printf("@cell {\"native_encoding_ok\":false}\n");fflush(stdout);return;}
    snprintf(cmd,sizeof(cmd),"AT+MIPOPEN=%d,\"TCP\",\"gadgets.impo.ai\",443,,0",id);
    int result=command(cmd,OPEN,id);
    printf("@cell {\"native_impo_tcp443\":%s,\"open_unknown\":%s,\"tls_verified\":false,\"application_payload_sent\":false}\n",result==1?"true":"false",result<0?"true":"false");fflush(stdout);
    if(result==1) {
        active_id=id;rx_start=rx_size=0;broken=false;
        run_tls_probe(id);
    }
    /* Even on an open timeout, this initially-unused slot belongs to us;
     * close it rather than blindly issuing a duplicate open. */
    snprintf(cmd,sizeof(cmd),"AT+MIPCLOSE=%d",id);
    int closed=command(cmd,TERMINAL,id);
    printf("@cell {\"native_cleanup_ack\":%s}\n",closed==1?"true":"false");fflush(stdout);
}
