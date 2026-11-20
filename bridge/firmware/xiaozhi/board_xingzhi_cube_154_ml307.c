/*
 * Copyright (c) Meta Platforms, Inc. and affiliates.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
/* Xingzhi Cube 1.54 TFT ML307, experimental Impo Wi-Fi port.
 * Hardware evidence: live SKU xingzhi-cube-1.54tft-ml307, ESP32-S3 rev0.2,
 * 16 MiB quad flash, 8 MiB octal PSRAM, USB 303a:1001.
 * Pin/format reference: xiaozhi-esp32-customized@5f250ec61465175bc8e91e795d15e52c12f0561f
 * main/boards/xingzhi-cube-1.54tft-ml307/{config.h,*.cc},
 * main/audio/codecs/no_audio_codec.cc. This is a board reference, NOT a
 * claim that the running 2.5.3 firmware was built from that commit.
 * SDK API/display glue: impo-gadget-sdk@f5542944, board_aipi.c and
 * board_m5stack_stickc_plus2.c (Apache-2.0 upstream, retained separately).
 * No ES8311/ES7210/I2C codec: separate 32-bit mono I2S RX and TX.
 * GPIO11/12 belong to ML307 and are deliberately untouched by this Wi-Fi port.
 * Physical microphone/amp part numbers and PCB revision remain unverified.
 */
#include <math.h>
#include <stdatomic.h>
#include "driver/i2s_std.h"
#include "driver/ledc.h"
#include "driver/rtc_io.h"
#include "driver/spi_master.h"
#include "esp_check.h"
#include "esp_codec_dev_defaults.h"
#include "esp_lcd_panel_io.h"
#include "esp_lcd_panel_ops.h"
#include "esp_lcd_panel_vendor.h"
#include "esp_lv_adapter.h"
#include "esp_sleep.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "impo_audio.h"
#include "impo_board.h"
#include "impo_mem.h"
#include "cube_pcm.h"

#define LCD_RES 240
#define LCD_HOST SPI3_HOST
#define LCD_SCLK GPIO_NUM_9
#define LCD_MOSI GPIO_NUM_10
#define LCD_CS GPIO_NUM_14
#define LCD_DC GPIO_NUM_8
#define LCD_RST GPIO_NUM_18
#define LCD_BL GPIO_NUM_13
#define DRAW_LINES 16
#define POWER_HOLD GPIO_NUM_21
#define TALK_GPIO GPIO_NUM_0
#define MENU_GPIO GPIO_NUM_40
#define UP_GPIO GPIO_NUM_39

static const char *TAG = "cube_board";
static esp_lcd_panel_handle_t s_panel;
static impo_gpio_button_t s_talk, s_menu, s_up;
static i2s_chan_handle_t s_tx, s_rx;
static bool s_tx_on, s_rx_on;
static atomic_int s_gain_q8 = 256;
static atomic_bool s_logged_tx_signal;

static esp_err_t init(void)
{
    ESP_RETURN_ON_ERROR(rtc_gpio_init(POWER_HOLD), TAG, "power hold");
    ESP_RETURN_ON_ERROR(rtc_gpio_hold_dis(POWER_HOLD), TAG, "power hold release");
    ESP_RETURN_ON_ERROR(rtc_gpio_set_direction(POWER_HOLD, RTC_GPIO_MODE_OUTPUT_ONLY), TAG, "power direction");
    ESP_RETURN_ON_ERROR(rtc_gpio_set_level(POWER_HOLD, 1), TAG, "power on");
    ESP_RETURN_ON_ERROR(rtc_gpio_hold_en(POWER_HOLD), TAG, "power hold on");
    ESP_RETURN_ON_ERROR(impo_gpio_button_init(&s_talk, TALK_GPIO), TAG, "talk");
    ESP_RETURN_ON_ERROR(impo_gpio_button_init(&s_menu, MENU_GPIO), TAG, "menu");
    return impo_gpio_button_init(&s_up, UP_GPIO);
}

static lv_display_t *display_start(lv_indev_t **touch)
{
    *touch = NULL;
    const ledc_timer_config_t timer = {
        .speed_mode = LEDC_LOW_SPEED_MODE, .duty_resolution = LEDC_TIMER_10_BIT,
        .timer_num = LEDC_TIMER_0, .freq_hz = 20000, .clk_cfg = LEDC_AUTO_CLK,
    };
    const ledc_channel_config_t backlight = {
        .gpio_num = LCD_BL, .speed_mode = LEDC_LOW_SPEED_MODE,
        .channel = LEDC_CHANNEL_0, .timer_sel = LEDC_TIMER_0, .duty = 0,
    };
    if (ledc_timer_config(&timer) != ESP_OK || ledc_channel_config(&backlight) != ESP_OK) return NULL;
    const spi_bus_config_t bus = {
        .sclk_io_num = LCD_SCLK, .mosi_io_num = LCD_MOSI, .miso_io_num = GPIO_NUM_NC,
        .quadwp_io_num = GPIO_NUM_NC, .quadhd_io_num = GPIO_NUM_NC,
        .max_transfer_sz = LCD_RES * DRAW_LINES * 2,
    };
    if (spi_bus_initialize(LCD_HOST, &bus, SPI_DMA_CH_AUTO) != ESP_OK) return NULL;
    esp_lcd_panel_io_handle_t io;
    const esp_lcd_panel_io_spi_config_t io_cfg = {
        .cs_gpio_num = LCD_CS, .dc_gpio_num = LCD_DC, .spi_mode = 3,
        .pclk_hz = 40 * 1000 * 1000, .trans_queue_depth = 10,
        .lcd_cmd_bits = 8, .lcd_param_bits = 8,
    };
    if (esp_lcd_new_panel_io_spi(LCD_HOST, &io_cfg, &io) != ESP_OK) return NULL;
    const esp_lcd_panel_dev_config_t panel_cfg = {
        .reset_gpio_num = LCD_RST, .rgb_ele_order = LCD_RGB_ELEMENT_ORDER_RGB,
        .bits_per_pixel = 16,
    };
    if (esp_lcd_new_panel_st7789(io, &panel_cfg, &s_panel) != ESP_OK) return NULL;
    if (esp_lcd_panel_reset(s_panel) != ESP_OK || esp_lcd_panel_init(s_panel) != ESP_OK
        || esp_lcd_panel_swap_xy(s_panel, false) != ESP_OK
        || esp_lcd_panel_mirror(s_panel, false, false) != ESP_OK
        || esp_lcd_panel_invert_color(s_panel, true) != ESP_OK
        || esp_lcd_panel_disp_on_off(s_panel, true) != ESP_OK) return NULL;

    esp_lv_adapter_config_t adapter = ESP_LV_ADAPTER_DEFAULT_CONFIG();
    adapter.task_core_id = IMPO_UI_CORE;
    adapter.task_priority = IMPO_UI_PRIORITY;
    if (esp_lv_adapter_init(&adapter) != ESP_OK) return NULL;
    const esp_lv_adapter_display_config_t cfg = {
        .panel = s_panel, .panel_io = io,
        .profile = {
            .interface = ESP_LV_ADAPTER_PANEL_IF_OTHER,
            .rotation = ESP_LV_ADAPTER_ROTATE_0,
            .hor_res = LCD_RES, .ver_res = LCD_RES, .buffer_height = DRAW_LINES,
            .use_psram = false, .require_double_buffer = true,
        },
        .tear_avoid_mode = ESP_LV_ADAPTER_TEAR_AVOID_MODE_NONE,
    };
    lv_display_t *display = esp_lv_adapter_register_display(&cfg);
    return display && esp_lv_adapter_start() == ESP_OK ? display : NULL;
}

static bool display_lock(int timeout_ms) { return esp_lv_adapter_lock(timeout_ms) == ESP_OK; }
static void set_brightness(int pct)
{
    ledc_set_duty(LEDC_LOW_SPEED_MODE, LEDC_CHANNEL_0, pct * 1023 / 100);
    ledc_update_duty(LEDC_LOW_SPEED_MODE, LEDC_CHANNEL_0);
}
static void panel_sleep(bool sleep) { esp_lcd_panel_disp_sleep(s_panel, sleep); }

/* Each esp_codec_dev has its own data interface; neither can disable the
 * other's controller. Software output volume is supplied by esp_codec_dev. */
static int tx_enable(const audio_codec_data_if_t *h, esp_codec_dev_type_t type, bool on)
{
    (void)h; (void)type;
    if (s_tx_on == on) return ESP_CODEC_DEV_OK;
    esp_err_t err = on ? i2s_channel_enable(s_tx) : i2s_channel_disable(s_tx);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "speaker I2S enable=%d: %s", on, esp_err_to_name(err));
        return ESP_CODEC_DEV_DRV_ERR;
    }
    s_tx_on = on;
    if (on) atomic_store(&s_logged_tx_signal, false);
    return ESP_CODEC_DEV_OK;
}
static int rx_enable(const audio_codec_data_if_t *h, esp_codec_dev_type_t type, bool on)
{
    (void)h; (void)type;
    if (s_rx_on == on) return ESP_CODEC_DEV_OK;
    esp_err_t err = on ? i2s_channel_enable(s_rx) : i2s_channel_disable(s_rx);
    if (err != ESP_OK) return ESP_CODEC_DEV_DRV_ERR;
    s_rx_on = on;
    return ESP_CODEC_DEV_OK;
}

static int mic_read(const audio_codec_data_if_t *h, uint8_t *data, int size)
{
    (void)h;
    if (size <= 0 || size % 4) return ESP_CODEC_DEV_READ_FAIL;
    int16_t *out = (int16_t *)data;
    int gain_q8 = atomic_load(&s_gain_q8);
    for (int frames = size / 4; frames > 0;) {
        int32_t raw[IMPO_AUDIO_CHUNK];
        int n = frames > IMPO_AUDIO_CHUNK ? IMPO_AUDIO_CHUNK : frames;
        size_t got = 0;
        if (i2s_channel_read(s_rx, raw, n * sizeof(*raw), &got, 1000) != ESP_OK
            || got != n * sizeof(*raw)) return ESP_CODEC_DEV_READ_FAIL;
        for (int i = 0; i < n; ++i) {
            int16_t pcm = cube_mic_pcm(raw[i], gain_q8);
            *out++ = pcm;
            *out++ = pcm; /* shared layer expects two slots, one physical mic */
        }
        frames -= n;
    }
    return ESP_CODEC_DEV_OK;
}
static int spk_write(const audio_codec_data_if_t *h, uint8_t *data, int size)
{
    (void)h;
    if (size <= 0 || size % 4) return ESP_CODEC_DEV_WRITE_FAIL;
    const int16_t *in = (const int16_t *)data;
    for (int frames = size / 4; frames > 0;) {
        /* Duplicate mono into both physical I2S slots. This accommodates
         * amplifier L/R selection without guessing or driving a CTRL pin.
         * Bound the stack below the former mono buffer's size. */
        int32_t raw[128 * 2];
        int n = frames > 128 ? 128 : frames;
        int peak = 0;
        for (int i = 0; i < n; ++i) {
            int v = in[i * 2];
            int magnitude = v < 0 ? -v : v;
            if (magnitude > peak) peak = magnitude;
            raw[2 * i] = raw[2 * i + 1] = cube_speaker_pcm(in[i * 2]);
        }
        size_t wrote = 0;
        size_t bytes = n * 2 * sizeof(*raw);
        esp_err_t err = i2s_channel_write(s_tx, raw, bytes, &wrote, 1000);
        if (err != ESP_OK || wrote != bytes) {
            ESP_LOGE(TAG, "speaker I2S write: %s, %u/%u bytes", esp_err_to_name(err),
                     (unsigned)wrote, (unsigned)bytes);
            return ESP_CODEC_DEV_WRITE_FAIL;
        }
        if (peak && !atomic_exchange(&s_logged_tx_signal, true)) {
            ESP_LOGI(TAG, "speaker nonzero PCM reached I2S: peak16=%d, TX=%d, bytes=%u; audible unverified",
                     peak, s_tx_on, (unsigned)wrote);
        }
        frames -= n;
        in += n * 2;
    }
    return ESP_CODEC_DEV_OK;
}
static void set_mic_gain(esp_codec_dev_handle_t mic, int db)
{
    (void)mic;
    atomic_store(&s_gain_q8, (int)(256.0f * powf(10.0f, db / 20.0f)));
}
static esp_err_t audio_init(esp_codec_dev_handle_t *spk, esp_codec_dev_handle_t *mic)
{
    /* Both buses run at Impo's 16 kHz. Its official voice path converts to
     * 24 kHz dictation and resamples returned audio; never relabel 16 as 24. */
    i2s_chan_config_t chan = I2S_CHANNEL_DEFAULT_CONFIG(I2S_NUM_0, I2S_ROLE_MASTER);
    chan.auto_clear = true;
    ESP_RETURN_ON_ERROR(i2s_new_channel(&chan, &s_tx, NULL), TAG, "speaker channel");
    chan.id = I2S_NUM_1;
    ESP_RETURN_ON_ERROR(i2s_new_channel(&chan, NULL, &s_rx), TAG, "mic channel");
    i2s_std_config_t cfg = {
        .clk_cfg = I2S_STD_CLK_DEFAULT_CONFIG(IMPO_AUDIO_RATE),
        .slot_cfg = I2S_STD_PHILIPS_SLOT_DEFAULT_CONFIG(I2S_DATA_BIT_WIDTH_32BIT, I2S_SLOT_MODE_STEREO),
        .gpio_cfg = { .mclk = I2S_GPIO_UNUSED, .bclk = GPIO_NUM_15, .ws = GPIO_NUM_16,
                      .dout = GPIO_NUM_7, .din = I2S_GPIO_UNUSED },
    };
    cfg.slot_cfg.slot_mask = I2S_STD_SLOT_BOTH;
    ESP_RETURN_ON_ERROR(i2s_channel_init_std_mode(s_tx, &cfg), TAG, "speaker I2S");
    cfg.gpio_cfg.bclk = GPIO_NUM_5;
    cfg.gpio_cfg.ws = GPIO_NUM_4;
    cfg.gpio_cfg.dout = I2S_GPIO_UNUSED;
    cfg.gpio_cfg.din = GPIO_NUM_6;
    cfg.slot_cfg.slot_mode = I2S_SLOT_MODE_MONO;
    cfg.slot_cfg.slot_mask = I2S_STD_SLOT_LEFT;
    ESP_RETURN_ON_ERROR(i2s_channel_init_std_mode(s_rx, &cfg), TAG, "mic I2S");
    static const audio_codec_data_if_t out_if = { .enable = tx_enable, .write = spk_write };
    static const audio_codec_data_if_t in_if = { .enable = rx_enable, .read = mic_read };
    esp_codec_dev_cfg_t out = { .dev_type = ESP_CODEC_DEV_TYPE_OUT, .data_if = &out_if };
    esp_codec_dev_cfg_t in = { .dev_type = ESP_CODEC_DEV_TYPE_IN, .data_if = &in_if };
    *spk = esp_codec_dev_new(&out);
    *mic = esp_codec_dev_new(&in);
    return *spk && *mic ? ESP_OK : ESP_FAIL;
}

static unsigned poll_buttons(void)
{
    unsigned events = impo_gpio_button_poll(&s_talk) | (impo_gpio_button_poll(&s_menu) << 2);
    if (impo_gpio_button_poll(&s_up) & IMPO_BTN_TALK_PRESS) events |= IMPO_BTN_UP;
    return events;
}
static esp_err_t power_off(void)
{
    set_brightness(0);
    esp_lcd_panel_disp_on_off(s_panel, false);
    ESP_RETURN_ON_ERROR(rtc_gpio_hold_dis(POWER_HOLD), TAG, "power hold release");
    ESP_RETURN_ON_ERROR(rtc_gpio_set_level(POWER_HOLD, 0), TAG, "power off");
    ESP_RETURN_ON_ERROR(rtc_gpio_hold_en(POWER_HOLD), TAG, "power off hold");
    esp_deep_sleep_start();
    return ESP_FAIL;
}
static const impo_board_t s_board = {
    .name = "Xingzhi Cube 1.54 TFT ML307 (Wi-Fi)",
    .width = LCD_RES, .height = LCD_RES, .round = false, .touch = false,
    .diagonal_in = 1.54f, .talk_button = "boot", .aux_button = "Vol+",
    .talk_hint = { LV_ALIGN_BOTTOM_LEFT, 8, -8 },
    .aux_hint = { LV_ALIGN_BOTTOM_RIGHT, -8, -8 }, .frame_ms = 40,
    .init = init, .display_start = display_start, .display_lock = display_lock,
    .display_unlock = esp_lv_adapter_unlock, .set_brightness = set_brightness,
    .panel_sleep = panel_sleep, .audio_init = audio_init, .mic_slot = 0,
    .set_mic_gain = set_mic_gain, .poll_buttons = poll_buttons, .power_off = power_off,
    /* No unverified battery gauge, camera, modem or movement capabilities. */
};
const impo_board_t *impo_board_get(void) { return &s_board; }
