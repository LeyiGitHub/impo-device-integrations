/* Use the firmware's synced seconds, never its nonstandard __wrap_time ABI.
 * The stock TLS configuration omits HAVE_TIME_DATE. This per-connection
 * verifier adds date checks without changing the native cloud TLS settings.
 */
#ifndef IMPO_NETWORK_CLOCK_H
#define IMPO_NETWORK_CLOCK_H
#include <stdint.h>
#include <stdbool.h>
#include "listen_system.h"
#include "mbedtls/x509_crt.h"

static bool impo_network_clock_now(int64_t *seconds)
{
    struct timeval tv = {0};
    if (!seconds || !ls_sys_time_is_valid() || ls_sys_get_time(&tv) != 0 ||
        tv.tv_sec < 1767225600LL || tv.tv_sec >= 253402300800LL) return false;
    *seconds = (int64_t)tv.tv_sec;
    return true;
}

/* Certificate dates are UTC. Avoid the app's wrapped gmtime_r (local time). */
static bool impo_network_utc_seconds(const mbedtls_x509_time *t, int64_t *out)
{
    static const unsigned char days_in_month[] = {31,28,31,30,31,30,31,31,30,31,30,31};
    if (!t || !out || t->year < 1 || t->year > 9999 || t->mon < 1 || t->mon > 12 ||
        t->hour < 0 || t->hour > 23 || t->min < 0 || t->min > 59 || t->sec < 0 || t->sec > 59)
        return false;
    bool leap = t->year % 4 == 0 && (t->year % 100 != 0 || t->year % 400 == 0);
    int max_day = days_in_month[t->mon-1] + (t->mon == 2 && leap);
    if (t->day < 1 || t->day > max_day) return false;
    int64_t y = t->year - 1;
    int64_t days = y*365 + y/4 - y/100 + y/400 - 719162;
    for (int m = 1; m < t->mon; ++m) days += days_in_month[m-1] + (m == 2 && leap);
    days += t->day - 1;
    *out = days*86400 + t->hour*3600 + t->min*60 + t->sec;
    return true;
}

static int impo_network_verify_clock(void *unused, mbedtls_x509_crt *cert,
                                     int depth, uint32_t *flags)
{
    (void)unused; (void)depth;
    int64_t now, start, end;
    if (!flags) return -1;
    if (!cert || !impo_network_clock_now(&now) ||
        !impo_network_utc_seconds(&cert->valid_from, &start) ||
        !impo_network_utc_seconds(&cert->valid_to, &end) || start > end) {
        *flags |= MBEDTLS_X509_BADCERT_OTHER;
        return 0;
    }
    if (now < start) *flags |= MBEDTLS_X509_BADCERT_FUTURE;
    if (now > end) *flags |= MBEDTLS_X509_BADCERT_EXPIRED;
    return 0; /* Never clear signature, hostname or trust-chain failure flags. */
}
#endif
