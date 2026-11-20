/* Verify TLS on the ESP over the raw AT TCP stream; never disable peer auth.
 * Only a credential-free HEAD / is sent. Certificate validity-date handling
 * matches the existing Impo build (no wall clock); chain/hostname required.
 */
#include <stdio.h>
#include <string.h>
#include "esp_crt_bundle.h"
#include "esp_timer.h"
#include "mbedtls/ssl.h"
#include "psa/crypto.h"
#include "bootloader_random.h"
#include "esp_heap_caps.h"

int native_send(const unsigned char *,size_t);
int native_recv(unsigned char *,size_t);
/* Exact exported signature checked in pinned IDF esp_crt_bundle.c. */
extern int esp_crt_verify_callback(void *,mbedtls_x509_crt *,int,uint32_t *);
static int trace_verify(void *ctx,mbedtls_x509_crt *crt,int depth,uint32_t *flags) {
    char issuer[256];
    if(mbedtls_x509_dn_gets(issuer,sizeof(issuer),&crt->issuer)>0) {
        for(char *p=issuer;*p;++p)if(*p=='"' || *p=='\\' || (unsigned char)*p<32)*p=' ';
        printf("@cell {\"certificate_depth\":%d,\"issuer\":\"%s\",\"flags_before\":%lu}\n",depth,issuer,(unsigned long)*flags);fflush(stdout);
    }
    return esp_crt_verify_callback(ctx,crt,depth,flags);
}
static int bio_send(void *ctx,const unsigned char *buf,size_t n) {
    int r=native_send(buf,n);return r<0?MBEDTLS_ERR_SSL_INTERNAL_ERROR:r;
}
static int bio_recv(void *ctx,unsigned char *buf,size_t n) {
    int r=native_recv(buf,n);
    return r<0?MBEDTLS_ERR_SSL_CONN_EOF:r==0?MBEDTLS_ERR_SSL_WANT_READ:r;
}
void run_tls_probe(int id) {
    /* RAM probe has no RF/ADC/I2S users: explicitly supply real entropy. */
    bootloader_random_enable();
    mbedtls_ssl_context ssl;mbedtls_ssl_config cfg;
    mbedtls_ssl_init(&ssl);mbedtls_ssl_config_init(&cfg);
    int rc=psa_crypto_init()==PSA_SUCCESS?0:-1;
    if(!rc)rc=mbedtls_ssl_config_defaults(&cfg,MBEDTLS_SSL_IS_CLIENT,MBEDTLS_SSL_TRANSPORT_STREAM,MBEDTLS_SSL_PRESET_DEFAULT);
    if(!rc) {
        mbedtls_ssl_conf_authmode(&cfg,MBEDTLS_SSL_VERIFY_REQUIRED);
        rc=esp_crt_bundle_attach(&cfg);
        if(!rc)mbedtls_ssl_conf_verify(&cfg,trace_verify,NULL);
    }
    if(!rc)rc=mbedtls_ssl_setup(&ssl,&cfg);
    if(!rc)rc=mbedtls_ssl_set_hostname(&ssl,"gadgets.impo.ai");
    if(!rc)mbedtls_ssl_set_bio(&ssl,NULL,bio_send,bio_recv,NULL);
    int64_t deadline=esp_timer_get_time()+45000000;
    printf("@cell {\"tls_setup_error\":%d,\"heap_before_handshake\":%u,\"largest_block\":%u}\n",rc,(unsigned)heap_caps_get_free_size(MALLOC_CAP_8BIT),(unsigned)heap_caps_get_largest_free_block(MALLOC_CAP_8BIT));fflush(stdout);
    if(!rc) {
        do {rc=mbedtls_ssl_handshake(&ssl);} while((rc==MBEDTLS_ERR_SSL_WANT_READ || rc==MBEDTLS_ERR_SSL_WANT_WRITE) && esp_timer_get_time()<deadline);
    }
    unsigned long verify=mbedtls_ssl_get_verify_result(&ssl);
    printf("@cell {\"native_tls_handshake\":%s,\"tls_error\":%d,\"verify_flags\":%lu}\n",rc==0 && verify==0?"true":"false",rc,verify);fflush(stdout);
    if(rc==0 && verify==0) {
        const char request[]="HEAD / HTTP/1.1\r\nHost: gadgets.impo.ai\r\nConnection: close\r\n\r\n";
        size_t sent=0;
        while(sent<sizeof(request)-1) {
            int n=mbedtls_ssl_write(&ssl,(const unsigned char*)request+sent,sizeof(request)-1-sent);
            if(n<=0) {rc=n;break;}sent+=n;
        }
        unsigned char response[512];size_t have=0;deadline=esp_timer_get_time()+20000000;
        while(sent==sizeof(request)-1 && have+1<sizeof(response) && esp_timer_get_time()<deadline) {
            int n=mbedtls_ssl_read(&ssl,response+have,sizeof(response)-1-have);
            if(n==MBEDTLS_ERR_SSL_WANT_READ || n==MBEDTLS_ERR_SSL_WANT_WRITE)continue;
            if(n<=0)break;
            have+=n;response[have]=0;
            if(strchr((char*)response,'\n'))break;
        }
        int status=0;if(have)sscanf((char*)response,"HTTP/%*s %d",&status);
        printf("@cell {\"native_https_status\":%d,\"credentials_sent\":false}\n",status);fflush(stdout);
    }
    mbedtls_ssl_free(&ssl);mbedtls_ssl_config_free(&cfg);
    bootloader_random_disable();
}
