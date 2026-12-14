/* SPDX-License-Identifier: Apache-2.0 */
#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include "esp_err.h"
esp_err_t echoear_wake_init(void);
void echoear_wake_feed(const int16_t *samples, size_t count);
unsigned echoear_wake_buttons(void);
bool echoear_wake_console(const char *line);
bool echoear_wake_ready(void);
