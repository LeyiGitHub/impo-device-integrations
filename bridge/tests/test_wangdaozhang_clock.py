"""Exercise the real app clock/certificate verifier with a broken time() ABI."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]


class NetworkClockTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which('cc'), 'Host C compiler required')
    def test_cold_boot_synced_seconds_and_certificate_dates(self):
        with tempfile.TemporaryDirectory() as td:
            td = Path(td)
            (td/'mbedtls').mkdir()
            (td/'listen_system.h').write_text('''#pragma once
#include <stdbool.h>
#include <sys/time.h>
bool ls_sys_time_is_valid(void);
int ls_sys_get_time(struct timeval *);
''')
            (td/'mbedtls/x509_crt.h').write_text('''#pragma once
#include <stdint.h>
typedef struct {int year,mon,day,hour,min,sec;} mbedtls_x509_time;
typedef struct {mbedtls_x509_time valid_from,valid_to;} mbedtls_x509_crt;
#define MBEDTLS_X509_BADCERT_EXPIRED 1
#define MBEDTLS_X509_BADCERT_NOT_TRUSTED 8
#define MBEDTLS_X509_BADCERT_OTHER 0x0100
#define MBEDTLS_X509_BADCERT_FUTURE 0x0200
''')
            (td/'check.c').write_text(r'''
#include <assert.h>
#include <stdio.h>
#include <time.h>
#include "network_clock.h"
static bool synced;
static int fail_clock, nonstandard_time_calls;
static int64_t actual_seconds;
bool ls_sys_time_is_valid(void) { return synced; }
int ls_sys_get_time(struct timeval *tv) {
    tv->tv_sec = actual_seconds; tv->tv_usec = 0; return fail_clock;
}
time_t time(time_t *out) {
    (void)out; ++nonstandard_time_calls; return (time_t)-306702728;
}
int main(void) {
    int64_t seconds = -1;
    actual_seconds = 1794990000; /* 2026-11-18 08:20:00 UTC */
    assert(!impo_network_clock_now(&seconds)); /* RTC value without boot sync */
    synced = true;
    assert(impo_network_clock_now(&seconds) && seconds == actual_seconds);
    fail_clock = -1; assert(!impo_network_clock_now(&seconds)); fail_clock = 0;
    actual_seconds = 0; assert(!impo_network_clock_now(&seconds));
    actual_seconds = 1794990000;
    mbedtls_x509_time t = {1970,1,1,0,0,0};
    assert(impo_network_utc_seconds(&t,&seconds) && seconds == 0);
    t = (mbedtls_x509_time){2024,2,29,0,0,0};
    assert(impo_network_utc_seconds(&t,&seconds) && seconds == 1709164800);
    t.year = 2023; assert(!impo_network_utc_seconds(&t,&seconds));
    t = (mbedtls_x509_time){2026,11,18,8,20,0};
    assert(impo_network_utc_seconds(&t,&seconds) && seconds == actual_seconds);
    t.sec = 60; assert(!impo_network_utc_seconds(&t,&seconds));
    mbedtls_x509_crt cert = {{2026,11,17,0,0,0},{2026,11,19,0,0,0}};
    uint32_t flags = MBEDTLS_X509_BADCERT_NOT_TRUSTED;
    assert(impo_network_verify_clock(NULL,&cert,0,&flags) == 0);
    assert(flags == MBEDTLS_X509_BADCERT_NOT_TRUSTED); /* never erase chain errors */
    flags = 0; cert.valid_from.day = 19;
    impo_network_verify_clock(NULL,&cert,0,&flags);
    assert(flags == MBEDTLS_X509_BADCERT_FUTURE);
    flags = 0; cert.valid_from.day = 16; cert.valid_to.day = 17;
    impo_network_verify_clock(NULL,&cert,0,&flags);
    assert(flags == MBEDTLS_X509_BADCERT_EXPIRED);
    cert.valid_from.day = cert.valid_to.day = 18;
    cert.valid_from.hour = cert.valid_to.hour = 8;
    cert.valid_from.min = cert.valid_to.min = 20;
    flags = 0; impo_network_verify_clock(NULL,&cert,0,&flags); assert(flags == 0);
    synced = false; flags = 0;
    impo_network_verify_clock(NULL,&cert,0,&flags);
    assert(flags == MBEDTLS_X509_BADCERT_OTHER);
    synced = true; cert.valid_to.mon = 13; flags = 0;
    impo_network_verify_clock(NULL,&cert,0,&flags);
    assert(flags == MBEDTLS_X509_BADCERT_OTHER);
    assert(nonstandard_time_calls == 0);
    puts("Cold boot clock and certificate dates passed");
}
''')
            compiled = subprocess.run([
                'cc', '-std=c11', '-Wall', '-Wextra', '-Werror', '-g',
                '-fsanitize=address,undefined', '-I'+str(td),
                '-I'+str(ROOT/'firmware/wangdaozhang'), str(td/'check.c'),
                '-o', str(td/'check')], capture_output=True, text=True)
            self.assertEqual(compiled.returncode, 0, compiled.stderr)
            result = subprocess.run([str(td/'check')], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('Cold boot clock and certificate dates passed', result.stdout)
