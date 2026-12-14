#!/usr/bin/env python3
"""Test the actual cellular HTTP branch: SNI/Host/path and redirect auth bounds."""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
sdk = here.parents[2] / ".impo-devices/xiaozhi/impo-gadget-sdk-cellular/esp32"
fakes = sdk / "tests/link_fakes"
harness = r'''
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "esp_http_client.h"
#include "vm_api.c"
void *esp_crt_bundle_attach=(void*)1;
static struct fake_esp_http_client {esp_http_client_config_t cfg;int status;} instance;
static int opens, redirects, auth_headers, mode;
int cube_cellular_proxy_open(const char *host,int port) {
 assert(!strcmp(host,"gadgets.impo.ai") && port==443);++opens;return 23456;
}
esp_http_client_handle_t esp_http_client_init(const esp_http_client_config_t *c) {
 assert(c->url==NULL && !strcmp(c->host,"127.0.0.1") && c->port==23456);
 assert(!strcmp(c->common_name,"gadgets.impo.ai"));
 assert(!strcmp(c->path,"/fetch_vms?x=1"));
 assert(c->transport_type==HTTP_TRANSPORT_OVER_SSL && c->crt_bundle_attach==(void*)1 && c->disable_auto_redirect);
 instance.cfg=*c;instance.status=mode==2?0:mode?307:200;return &instance;
}
esp_err_t esp_http_client_set_header(esp_http_client_handle_t c,const char *k,const char *v) {
 if(!strcmp(k,"Host"))assert(!strcmp(v,"gadgets.impo.ai"));
 if(!strcmp(k,"Authorization")){assert(!strcmp(v,"Bearer test-fixture"));++auth_headers;}return 0;
}
esp_err_t esp_http_client_set_post_field(esp_http_client_handle_t c,const char *d,int n){return 0;}
esp_err_t esp_http_client_perform(esp_http_client_handle_t c) {
 esp_http_client_event_t e={.user_data=c->cfg.user_data,.client=c};
 if(mode){
  if(mode==2){e.event_id=HTTP_EVENT_ON_DATA;e.data="partial";e.data_len=7;c->cfg.event_handler(&e);}
  e.event_id=HTTP_EVENT_REDIRECT;return c->cfg.event_handler(&e);
 }
 e.event_id=HTTP_EVENT_ON_DATA;e.data="{}";e.data_len=2;return c->cfg.event_handler(&e);
}
int esp_http_client_get_status_code(esp_http_client_handle_t c){return c->status;}
esp_err_t esp_http_client_cleanup(esp_http_client_handle_t c){return 0;}
esp_err_t esp_http_client_get_url(esp_http_client_handle_t c,char *s,int n){assert(!"must not resolve a cellular redirect");return -1;}
esp_err_t esp_http_client_delete_header(esp_http_client_handle_t c,const char *h){return 0;}
esp_err_t esp_http_client_set_redirection(esp_http_client_handle_t c){++redirects;return 0;}
const char *esp_err_to_name(esp_err_t err){return "fake error";}
int main(void){
 resp_buf_t r={0};int status=0;
 assert(http_json("https://gadgets.impo.ai/fetch_vms?x=1",HTTP_METHOD_GET,"Bearer test-fixture",NULL,&r,&status)==0);
 assert(status==200 && r.len==2 && opens==1 && auth_headers==1);free(r.buf);
 mode=1;r=(resp_buf_t){0};
 assert(http_json("https://gadgets.impo.ai/fetch_vms?x=1",HTTP_METHOD_GET,"Bearer test-fixture",NULL,&r,&status)!=0);
 assert(status==307 && redirects==0 && auth_headers==2);free(r.buf);
 mode=2;r=(resp_buf_t){0};int before=opens;
 assert(http_json_with_retries("https://gadgets.impo.ai/fetch_vms?x=1",HTTP_METHOD_GET,"Bearer test-fixture",NULL,&r,&status)!=0);
 assert(opens==before+1 && redirects==0 && r.buf==NULL && r.len==0 && auth_headers==3);
 r=(resp_buf_t){0};before=opens;
 for(const char **u=(const char*[]){"http://gadgets.impo.ai/","https://user@gadgets.impo.ai/","https://gadgets.impo.ai:80/",NULL};*u;++u)
  assert(http_json(*u,HTTP_METHOD_GET,"Bearer test-fixture",NULL,&r,&status)!=0);
 assert(opens==before && auth_headers==3);
 puts("cellular HTTP auth boundaries passed");
}
'''
with tempfile.TemporaryDirectory() as d:
    temp = Path(d)
    http_header = (fakes / "esp_http_client.h").read_text().replace(
        "    const char *url;", "    const char *url;\n    const char *host,*path,*common_name;\n    int port,transport_type;")
    (temp / "esp_http_client.h").write_text(http_header + "\n#define HTTP_TRANSPORT_OVER_SSL 2\n")
    source = temp / "http.c"
    source.write_text(harness)
    target = temp / "http"
    subprocess.run(["cc", "-std=c11", "-D_GNU_SOURCE", "-DCONFIG_CUBE_CELLULAR=1",
                    "-include", str(sdk / "tests/host_compat.h"),
                    "-g", "-O1", "-fsanitize=address,undefined", "-fno-omit-frame-pointer",
                    "-I", str(temp), "-I", str(fakes), "-I", str(sdk / "main"),
                    str(source), str(fakes / "cJSON.c"), "-o", str(target)], check=True)
    subprocess.run([str(target)], check=True, timeout=15)
