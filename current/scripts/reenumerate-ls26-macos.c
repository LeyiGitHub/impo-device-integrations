/* Explicit, one-shot host USB recovery. No firmware commands or configuration.
 * Apple IOUSBLib.h USBDeviceReEnumerate(options=0) emulates unplug/replug.
 * Normal USBDeviceOpen only: never seize, capture drivers, or require root.
 * Compile: xcrun clang -framework IOKit -framework CoreFoundation FILE -o OUT
 * Run manually with the verified 16-hex USB serial. Not a Gadget command.
 */
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/usb/IOUSBLib.h>
#include <ctype.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

static int number_is(io_service_t service, CFStringRef key, int expected) {
    CFTypeRef value = IORegistryEntryCreateCFProperty(service, key, kCFAllocatorDefault, 0);
    int actual = -1;
    if (value && CFGetTypeID(value) == CFNumberGetTypeID())
        CFNumberGetValue(value, kCFNumberIntType, &actual);
    if (value) CFRelease(value);
    return actual == expected;
}

int main(int argc, char **argv) {
    if (argc != 2 || strlen(argv[1]) != 16) return 2;
    for (int i = 0; i < 16; i++) if (!isxdigit((unsigned char)argv[1][i])) return 2;
    alarm(10);
    io_iterator_t iterator = IO_OBJECT_NULL;
    kern_return_t kr = IOServiceGetMatchingServices(kIOMainPortDefault, IOServiceMatching("IOUSBDevice"), &iterator);
    if (kr != KERN_SUCCESS) return 3;
    io_service_t found = IO_OBJECT_NULL, item;
    unsigned matches = 0;
    while ((item = IOIteratorNext(iterator))) {
        CFTypeRef serial = IORegistryEntryCreateCFProperty(item, CFSTR("USB Serial Number"), kCFAllocatorDefault, 0);
        char text[128] = {0};
        int equal = serial && CFGetTypeID(serial) == CFStringGetTypeID() &&
            CFStringGetCString(serial, text, sizeof(text), kCFStringEncodingUTF8) &&
            strcasecmp(text, argv[1]) == 0;
        if (serial) CFRelease(serial);
        if (equal && number_is(item, CFSTR("idVendor"), 0x0483) && number_is(item, CFSTR("idProduct"), 0x0adb)) {
            matches++;
            if (!found) { found = item; continue; }
        }
        IOObjectRelease(item);
    }
    IOObjectRelease(iterator);
    if (matches != 1) {
        if (found) IOObjectRelease(found);
        printf("exact_target_matches=%u; no operation\n", matches);
        return 4;
    }
    IOCFPlugInInterface **plugin = NULL;
    IOUSBDeviceInterface650 **device = NULL;
    SInt32 score = 0;
    kr = IOCreatePlugInInterfaceForService(found, kIOUSBDeviceUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
    IOObjectRelease(found);
    if (kr != KERN_SUCCESS || !plugin) { puts("device_interface_unavailable; no operation"); return 5; }
    HRESULT result = (*plugin)->QueryInterface(plugin, CFUUIDGetUUIDBytes(kIOUSBDeviceInterfaceID650), (LPVOID *)&device);
    (*plugin)->Release(plugin);
    if (result || !device) { puts("device_interface_query_failed; no operation"); return 6; }
    kr = (*device)->USBDeviceOpen(device);
    printf("normal_device_open=0x%08x\n", kr);
    fflush(stdout);
    if (kr != kIOReturnSuccess) { (*device)->Release(device); return 7; }
    kr = (*device)->USBDeviceReEnumerate(device, 0);
    printf("host_reenumerate_return=0x%08x; verify enumeration and ADB separately\n", kr);
    (*device)->USBDeviceClose(device);
    (*device)->Release(device);
    return kr == kIOReturnSuccess ? 0 : 8;
}
