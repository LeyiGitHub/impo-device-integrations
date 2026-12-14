/* macOS EC800M read-only inventory: fixed queries only, no download/reset/write.
 * stdout is the raw AT response; caller must save it in a private directory.
 */
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/usb/IOUSBLib.h>
#include <stdio.h>
#include <string.h>
#include <time.h>

static const char *allowed[] = {
    "AT", "ATI", "AT+CGMR", "AT+CGSN", "AT+QGMR", "AT+CSUB",
    "AT+QFLDS", "AT+QFLST=\"*\"", "AT+QFLST=\"UFS:*\"",
    "AT+QFDWL=?", "AT+QFOPEN=?", "AT+QFREAD=?", "AT+QFSIZE=?",
    "AT+QFMD5=?", "AT+CLAC", "AT+WIFIVERTEST", "AT+VOLUMETEST?",
    "AT*READFLASH=?", "AT*READFLASH=0,16", "AT+FLASHBP?"
};
static int contains(const char *data, size_t size, const char *needle) {
    size_t n=strlen(needle);
    for(size_t i=0;i+n<=size;++i)if(!memcmp(data+i,needle,n))return 1;
    return 0;
}
static int prop(io_registry_entry_t e, const char *key, int recurse) {
    CFStringRef k = CFStringCreateWithCString(NULL, key, kCFStringEncodingUTF8);
    CFTypeRef v = recurse ? IORegistryEntrySearchCFProperty(e,kIOServicePlane,k,NULL,
        kIORegistryIterateRecursively|kIORegistryIterateParents) : IORegistryEntryCreateCFProperty(e,k,NULL,0);
    int n = -1;
    if (v && CFGetTypeID(v)==CFNumberGetTypeID()) CFNumberGetValue(v,kCFNumberIntType,&n);
    if (v) CFRelease(v);
    CFRelease(k);
    return n;
}
static double now(void) {
    struct timespec t;clock_gettime(CLOCK_MONOTONIC,&t);
    return t.tv_sec + t.tv_nsec/1e9;
}
int main(int argc, char **argv) {
    int valid=0;
    if (argc!=2) { fprintf(stderr,"one fixed read-only query required\n");return 2; }
    int passive=!strcmp(argv[1],"--passive-diag");
    if(passive)valid=1;
    for (unsigned i=0;i<sizeof(allowed)/sizeof(allowed[0]);++i)
        if (!strcmp(argv[1],allowed[i])) valid=1;
    if (!valid) { fprintf(stderr,"query not in read-only allowlist\n");return 2; }
    io_iterator_t iter=0;io_service_t e,selected=0;
    unsigned matches=0;
    IOReturn kr=IOServiceGetMatchingServices(kIOMainPortDefault,IOServiceMatching("IOUSBHostInterface"),&iter);
    if (kr) return 3;
    while ((e=IOIteratorNext(iter))) {
        if (prop(e,"idVendor",1)==0x2c7c && prop(e,"idProduct",1)==0x6002 &&
            prop(e,"bInterfaceClass",0)==255 && prop(e,"bInterfaceNumber",0)==(passive?2:3)) {
            ++matches;if (!selected) { selected=e;IOObjectRetain(e); }
        }
        IOObjectRelease(e);
    }
    IOObjectRelease(iter);
    if (matches!=1) { if(selected)IOObjectRelease(selected);fprintf(stderr,"expected exactly one EC800M AT interface\n");return 3; }
    IOCFPlugInInterface **plug=NULL;SInt32 score=0;IOUSBInterfaceInterface300 **u=NULL;
    kr=IOCreatePlugInInterfaceForService(selected,kIOUSBInterfaceUserClientTypeID,kIOCFPlugInInterfaceID,&plug,&score);
    IOObjectRelease(selected);
    if(kr||!plug)return 4;
    HRESULT hr=(*plug)->QueryInterface(plug,CFUUIDGetUUIDBytes(kIOUSBInterfaceInterfaceID300),(LPVOID*)&u);
    (*plug)->Release(plug);
    if(hr||!u)return 4;
    kr=(*u)->USBInterfaceOpen(u);
    if(kr){(*u)->Release(u);fprintf(stderr,"AT interface unavailable: %x\n",kr);return 4;}
    UInt8 count=0,in=0,out=0;(*u)->GetNumEndpoints(u,&count);
    for(UInt8 pipe=1;pipe<=count;pipe++) {
        UInt8 dir=0,n=0,type=0,interval=0;UInt16 max=0;
        kr=(*u)->GetPipeProperties(u,pipe,&dir,&n,&type,&max,&interval);
        if(!kr&&type==kUSBBulk){if(dir==kUSBIn)in=pipe;else out=pipe;}
    }
    int status=5;
    if(in&&out) {
        if(passive) {
            double until=now()+15.0;size_t total=0;
            while(now()<until && total<1024*1024) {
                char buf[8192];UInt32 length=sizeof(buf);
                kr=(*u)->ReadPipeTO(u,in,buf,&length,250,500);
                if(!kr && length){fwrite(buf,1,length,stdout);total+=length;}
            }
            fprintf(stderr,"passive_diag_bytes=%zu; host_protocol_writes=0\n",total);
            (*u)->USBInterfaceClose(u);(*u)->Release(u);
            return 0;
        }
        char cmd[128];snprintf(cmd,sizeof(cmd),"%s\r\n",argv[1]);
        kr=(*u)->WritePipeTO(u,out,cmd,(UInt32)strlen(cmd),1000,1500);
        if(!kr) {
            char all[131073];size_t used=0;double until=now()+8.0;
            status=6;
            while(now()<until&&used<sizeof(all)-1) {
                UInt32 length=(UInt32)(sizeof(all)-1-used);
                kr=(*u)->ReadPipeTO(u,in,all+used,&length,250,500);
                if(kr)continue;
                used+=length;all[used]=0;
                if(contains(all,used,"\r\nOK\r\n")||contains(all,used,"\r\nERROR\r\n")||contains(all,used,"+CME ERROR:")) {
                    status=0;break;
                }
            }
            if(used)fwrite(all,1,used,stdout);
        }
    }
    (*u)->USBInterfaceClose(u);(*u)->Release(u);
    return status;
}
