/* Temporary RAM-only diagnostic for the exact Cube ML307 UART.
 * No NVS, Wi-Fi, flash, APN, SIM, modem-reset or network-write commands.
 * Pin evidence: matching SKU reference @5f250ec6. Never use on another board.
 */
#include <stdio.h>
#include <stdbool.h>
#include <string.h>
#include <stdlib.h>
#include "driver/gpio.h"
#include "driver/uart.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

#define PORT UART_NUM_1
void run_ppp_probe(bool resume);
void run_native_probe(void);

static void report(const char *cmd, const char *line) {
    /* Print only these bounded diagnostic fields; never IMEI, ICCID or APN. */
    if (!strcmp(line, "OK") || !strcmp(line, "ERROR") || !strncmp(line, "+CME ERROR:", 11)) {
        printf("@cell {\"query\":\"%s\",\"terminal\":\"%s\"}\n", cmd, line);
    } else if (!strcmp(cmd, "ATI") && !strncmp(line, "ML307", 5)) {
        printf("@cell {\"module\":\"%.80s\"}\n", line);
    } else if (!strcmp(cmd, "AT+CPIN?") && !strncmp(line, "+CPIN:", 6)) {
        printf("@cell {\"sim_ready\":%s}\n", strstr(line, "READY") ? "true" : "false");
    } else if (!strcmp(cmd, "AT+CSQ") && !strncmp(line, "+CSQ:", 5)) {
        int csq = -1, ber = -1;
        if (sscanf(line, "+CSQ: %d,%d", &csq, &ber) == 2)
            printf("@cell {\"csq\":%d,\"ber\":%d}\n", csq, ber);
    } else if (!strcmp(cmd, "AT+CEREG?") && !strncmp(line, "+CEREG:", 7)) {
        int mode = -1, stat = -1;
        if (sscanf(line, "+CEREG: %d,%d", &mode, &stat) == 2)
            printf("@cell {\"registration\":%d}\n", stat);
    } else if (!strcmp(cmd, "AT+MIPCALL?") && !strncmp(line, "+MIPCALL:", 9)) {
        int cid = -1, active = -1;
        if (sscanf(line, "+MIPCALL: %d,%d", &cid, &active) == 2)
            printf("@cell {\"context\":%d,\"active\":%d,\"ip_reported\":%s}\n", cid, active, strchr(line, '.') ? "true" : "false");
    } else if (!strcmp(cmd, "AT+CGDATA=?") && !strncmp(line, "+CGDATA:", 8)) {
        printf("@cell {\"cgdata_advertises_ppp\":%s}\n", strstr(line, "PPP") ? "true" : "false");
    } else if (!strcmp(cmd, "AT+MIPOPEN=?") && !strncmp(line, "+MIPOPEN:", 9)) {
        printf("@cell {\"mipopen_test_supported\":true}\n");
    }
    fflush(stdout);
}

static bool query(const char *cmd) {
    uart_flush_input(PORT);
    char wire[96];
    int n = snprintf(wire, sizeof(wire), "%s\r\n", cmd);
    if (n <= 0 || n >= sizeof(wire) || uart_write_bytes(PORT, wire, n) != n) return false;
    char line[256]; size_t used = 0; bool overflow = false;
    int64_t deadline = esp_timer_get_time() + 3000000;
    while (esp_timer_get_time() < deadline) {
        uint8_t c;
        if (uart_read_bytes(PORT, &c, 1, pdMS_TO_TICKS(30)) != 1) continue;
        if (c == '\r') continue;
        if (c == '\n') {
            line[used] = 0;
            if (!overflow && used) {
                report(cmd, line);
                if (!strcmp(line, "OK")) return true;
                if (!strcmp(line, "ERROR") || !strncmp(line, "+CME ERROR:", 11)) return false;
            }
            used = 0; overflow = false;
        } else if (c >= 32 && c < 127) {
            if (used + 1 < sizeof(line)) line[used++] = c;
            else overflow = true;
        }
    }
    printf("@cell {\"query\":\"%s\",\"timeout\":true}\n", cmd);fflush(stdout);
    return false;
}

void app_main(void) {
    /* Existing board latch: keep USB/battery power alive during diagnosis. */
    gpio_set_direction(GPIO_NUM_21, GPIO_MODE_OUTPUT);
    gpio_set_level(GPIO_NUM_21, 1);
    uart_config_t cfg = {.baud_rate = 921600, .data_bits = UART_DATA_8_BITS,
        .parity = UART_PARITY_DISABLE, .stop_bits = UART_STOP_BITS_1,
        .flow_ctrl = UART_HW_FLOWCTRL_DISABLE, .source_clk = UART_SCLK_DEFAULT};
    ESP_ERROR_CHECK(uart_driver_install(PORT, 4096, 0, 0, NULL, 0));
    ESP_ERROR_CHECK(uart_param_config(PORT, &cfg));
    ESP_ERROR_CHECK(uart_set_pin(PORT, GPIO_NUM_12, GPIO_NUM_11, UART_PIN_NO_CHANGE, UART_PIN_NO_CHANGE));
    /* Allow the host to reattach to USB after esptool load-ram. */
    vTaskDelay(pdMS_TO_TICKS(2500));
    printf("@cell {\"probe\":\"ram-only-native-tls\",\"apn_or_flash_writes\":false}\n");fflush(stdout);
    bool detected = query("AT");
    if (!detected) {
        ESP_ERROR_CHECK(uart_set_baudrate(PORT, 115200));
        detected = query("AT");
    }
    if (detected) {
        const char *queries[] = {"ATI", "AT+CPIN?", "AT+CEREG?", "AT+CSQ", "AT+MIPCALL?", "AT+CGDATA=?", "AT+MIPOPEN=?"};
        for (size_t i = 0; i < sizeof(queries)/sizeof(queries[0]); ++i) {
            query(queries[i]); vTaskDelay(pdMS_TO_TICKS(150));
        }
        /* UART PPP was explicitly refused in the preceding bounded tests.
         * Do not keep dialing. Validate the vendor's native TCP path instead. */
        run_native_probe();
    } else {
        printf("@cell {\"modem_at_unavailable\":true}\n");fflush(stdout);
    }
    printf("@cell {\"finished\":true,\"return_to_flash_app\":true}\n");fflush(stdout);
    uart_driver_delete(PORT);
    vTaskDelay(pdMS_TO_TICKS(1500));
    esp_restart();
}
