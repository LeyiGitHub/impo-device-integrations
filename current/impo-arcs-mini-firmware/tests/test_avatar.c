/* SPDX-License-Identifier: MIT */
#undef malloc
#include <assert.h>
#include <stdlib.h>
#include <stdio.h>
#include "impo_arcs_avatar.h"

static unsigned allocations;
void *avatar_alloc(size_t bytes)
{
    assert(bytes == 8192);
    return ++allocations == 1 ? NULL : malloc(bytes);
}
int main(void)
{
    uint16_t pixels[100 * 100];
    for (unsigned i=0;i<10000;i++) pixels[i]=0x1234;
    assert(!impo_arcs_avatar_render(pixels,100,100,99,0,64,IMPO_ARCS_AVATAR_IDLE,0,0));
    assert(!impo_arcs_avatar_render(pixels,100,100,0,0,0,IMPO_ARCS_AVATAR_IDLE,0,0));
    assert(!impo_arcs_avatar_render(pixels,100,100,0,0,64,(impo_arcs_avatar_mode_t)-1,0,0));
    assert(!allocations);
    assert(!impo_arcs_avatar_render(pixels,100,100,18,18,64,IMPO_ARCS_AVATAR_IDLE,0,0));
    for (unsigned i=0;i<10000;i++) assert(pixels[i]==0x1234);
    assert(impo_arcs_avatar_render(pixels,100,100,18,18,64,IMPO_ARCS_AVATAR_IDLE,400,0));
    unsigned warm=0,cream=0;
    for (unsigned y=0;y<100;y++) for(unsigned x=0;x<100;x++) {
        uint16_t c=pixels[y*100+x];
        if(x<18 || x>=82 || y<18 || y>=82) assert(c==0x1234);
        else {
            unsigned red=(c>>11)&31,green=(c>>5)&63,blue=c&31;
            if(red>20 && green>15 && green<48 && blue<16) warm++;
            if(red>25 && green>45 && blue>20) cream++;
        }
    }
    assert(warm>30 && cream>20);
    for(unsigned mode=0;mode<=IMPO_ARCS_AVATAR_OFF;mode++) {
        assert(impo_arcs_avatar_render(pixels,100,100,18,18,64,(impo_arcs_avatar_mode_t)mode,UINT32_MAX-20,0));
        assert(impo_arcs_avatar_render(pixels,100,100,18,18,64,(impo_arcs_avatar_mode_t)mode,20,1));
    }
    assert(allocations==2);
    puts("Robin: allocation failure/retry, bounds, RGB565 bird colors, modes and uptime wrap passed");
}
