#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <string.h>
/* Deliberately narrow API URL parser: only DNS HTTPS on 443, no userinfo,
 * fragments, escapes in the host, controls or AT/HTTP delimiters. */
static bool cube_cellular_parse_url(const char *url,char *host,size_t host_cap,char *path,size_t path_cap) {
    if(!url || !host || !path || !host_cap || path_cap<2 || strncmp(url,"https://",8))return false;
    for(const unsigned char *p=(const unsigned char*)url;*p;++p)if(*p<=32 || *p==127 || *p=='#')return false;
    const char *begin=url+8,*end=begin;
    while(*end && *end!='/' && *end!='?')++end;
    const char *colon=(const char*)memchr(begin,':',(size_t)(end-begin));
    const char *host_end=colon?colon:end;
    if(colon && ((end-colon)!=4 || memcmp(colon,":443",4)))return false;
    size_t n=(size_t)(host_end-begin);
    if(!n || n>253 || n>=host_cap)return false;
    for(size_t i=0;i<n;++i) {
        char c=begin[i];
        if(!((c>='a'&&c<='z')||(c>='A'&&c<='Z')||(c>='0'&&c<='9')||c=='.'||c=='-'))return false;
    }
    size_t extra=*end=='?'?1:0,length=strlen(end);
    if((length?length+extra:1)>=path_cap)return false;
    memcpy(host,begin,n);host[n]=0;
    if(!length) {path[0]='/';path[1]=0;}
    else {if(extra)path[0]='/';memcpy(path+extra,end,length+1);}
    return true;
}
