#include "wifi_board.h"
#include "codecs/box_audio_codec.h"
#include "display/lcd_display.h"
#include "display/emote_display.h"
#include "application.h"
#include "button.h"
#include "config.h"
#include "mcp_server.h"
#include "adc_battery_monitor.h"
#include "led/gpio_led.h"
#include "disp_init_data.h"
#include "liveness_engine.h"

#include <esp_log.h>
#include <driver/i2c_master.h>
#include <driver/spi_master.h>
#include <esp_lcd_panel_io.h>
#include <esp_lcd_panel_ops.h>
#include <esp_lcd_st77916.h>
#include <esp_lcd_touch_cst816s.h>
#include <esp_lvgl_port.h>
#include <lvgl.h>

#define TAG "EchoEar-2ST"

class EchoEar2stBoard : public WifiBoard {
private:
    Button boot_button_;
    Button key_button_;
    i2c_master_bus_handle_t i2c_bus_ = nullptr;
    Display* display_ = nullptr;
    esp_lcd_touch_handle_t touch_ = nullptr;
    AdcBatteryMonitor* battery_monitor_ = nullptr;

    void InitializeI2c() {
        i2c_master_bus_config_t i2c_bus_cfg = {
            .i2c_port = AUDIO_I2C_NUM,
            .sda_io_num = AUDIO_CODEC_I2C_SDA_PIN,
            .scl_io_num = AUDIO_CODEC_I2C_SCL_PIN,
            .clk_source = I2C_CLK_SRC_DEFAULT,
            .glitch_ignore_cnt = 7,
            .intr_priority = 0,
            .trans_queue_depth = 0,
            .flags = {
                .enable_internal_pullup = 1,
            },
        };
        ESP_ERROR_CHECK(i2c_new_master_bus(&i2c_bus_cfg, &i2c_bus_));
    }

    void InitializeSpi() {
        ESP_LOGI(TAG, "Initialize QSPI bus");

        const spi_bus_config_t bus_config = TAIJIPI_ST77916_PANEL_BUS_QSPI_CONFIG(
            QSPI_PIN_NUM_LCD_PCLK,
            QSPI_PIN_NUM_LCD_DATA0,
            QSPI_PIN_NUM_LCD_DATA1,
            QSPI_PIN_NUM_LCD_DATA2,
            QSPI_PIN_NUM_LCD_DATA3,
            QSPI_LCD_H_RES * 80 * sizeof(uint16_t));
        ESP_ERROR_CHECK(spi_bus_initialize(QSPI_LCD_HOST, &bus_config, SPI_DMA_CH_AUTO));
    }

    void InitializeDisplay() {
        esp_lcd_panel_io_handle_t panel_io = nullptr;
        esp_lcd_panel_handle_t panel = nullptr;

        ESP_LOGI(TAG, "Install ST77916 panel IO");
        esp_lcd_panel_io_spi_config_t io_config = {};
        io_config.dc_gpio_num = QSPI_PIN_NUM_LCD_DC;
        io_config.cs_gpio_num = QSPI_PIN_NUM_LCD_CS;
        io_config.pclk_hz = QSPI_LCD_PIXEL_CLOCK_HZ;
        io_config.lcd_cmd_bits = 32;
        io_config.lcd_param_bits = 8;
        io_config.spi_mode = 0;
        io_config.trans_queue_depth = 10;
        io_config.flags.quad_mode = true;
        ESP_ERROR_CHECK(esp_lcd_new_panel_io_spi((esp_lcd_spi_bus_handle_t)QSPI_LCD_HOST, &io_config, &panel_io));

        ESP_LOGI(TAG, "Install ST77916 panel driver");
        st77916_vendor_config_t vendor_config = {
            .init_cmds = echoear_2st_lcd_init_cmds,
            .init_cmds_size = sizeof(echoear_2st_lcd_init_cmds) / sizeof(echoear_2st_lcd_init_cmds[0]),
            .flags = {
                .use_qspi_interface = 1,
            },
        };
        esp_lcd_panel_dev_config_t panel_config = {};
        panel_config.reset_gpio_num = QSPI_PIN_NUM_LCD_RST;
        panel_config.rgb_ele_order = LCD_RGB_ELEMENT_ORDER_RGB;
        panel_config.bits_per_pixel = QSPI_LCD_BIT_PER_PIXEL;
        panel_config.vendor_config = &vendor_config;

        ESP_ERROR_CHECK(esp_lcd_new_panel_st77916(panel_io, &panel_config, &panel));
        ESP_ERROR_CHECK(esp_lcd_panel_reset(panel));
        ESP_ERROR_CHECK(esp_lcd_panel_init(panel));
        ESP_ERROR_CHECK(esp_lcd_panel_invert_color(panel, DISPLAY_INVERT_COLOR));
        ESP_ERROR_CHECK(esp_lcd_panel_swap_xy(panel, DISPLAY_SWAP_XY));
        ESP_ERROR_CHECK(esp_lcd_panel_mirror(panel, DISPLAY_MIRROR_X, DISPLAY_MIRROR_Y));
        ESP_ERROR_CHECK(esp_lcd_panel_disp_on_off(panel, true));

#if CONFIG_USE_EMOTE_MESSAGE_STYLE
        display_ = new emote::EmoteDisplay(panel, panel_io, DISPLAY_WIDTH, DISPLAY_HEIGHT);
#else
        display_ = new SpiLcdDisplay(panel_io, panel,
            DISPLAY_WIDTH, DISPLAY_HEIGHT, DISPLAY_OFFSET_X, DISPLAY_OFFSET_Y,
            DISPLAY_MIRROR_X, DISPLAY_MIRROR_Y, DISPLAY_SWAP_XY);
#endif
    }

    void InitializeTouch() {
        esp_lcd_panel_io_handle_t touch_io = nullptr;
        esp_lcd_panel_io_i2c_config_t touch_io_config = {
            .dev_addr = ESP_LCD_TOUCH_IO_I2C_CST816S_ADDRESS,
            .on_color_trans_done = nullptr,
            .user_ctx = nullptr,
            .control_phase_bytes = 1,
            .dc_bit_offset = 0,
            .lcd_cmd_bits = 8,
            .lcd_param_bits = 0,
            .flags = {
                .dc_low_on_data = 0,
                .disable_control_phase = 1,
            },
        };
        touch_io_config.scl_speed_hz = 100 * 1000;
        esp_err_t ret = esp_lcd_new_panel_io_i2c(i2c_bus_, &touch_io_config, &touch_io);
        if (ret != ESP_OK) {
            ESP_LOGW(TAG, "Touch IO init failed: %s", esp_err_to_name(ret));
            return;
        }

        esp_lcd_touch_config_t touch_config = {
            .x_max = DISPLAY_WIDTH,
            .y_max = DISPLAY_HEIGHT,
            .rst_gpio_num = TP_PIN_NUM_RST,
            .int_gpio_num = TP_PIN_NUM_INT,
            .levels = {
                .reset = 0,
                .interrupt = 0,
            },
            .flags = {
                .swap_xy = 0,
                .mirror_x = 0,
                .mirror_y = 0,
            },
        };

        ret = esp_lcd_touch_new_i2c_cst816s(touch_io, &touch_config, &touch_);
        if (ret != ESP_OK) {
            ESP_LOGW(TAG, "Touch controller init failed: %s", esp_err_to_name(ret));
            return;
        }

        lv_display_t* lvgl_display = lv_display_get_default();
        if (lvgl_display != nullptr) {
            const lvgl_port_touch_cfg_t lvgl_touch_config = {
                .disp = lvgl_display,
                .handle = touch_,
            };
            lvgl_port_add_touch(&lvgl_touch_config);

            lv_obj_t* screen = lv_screen_active();
            if (screen != nullptr) {
                lv_obj_add_flag(screen, LV_OBJ_FLAG_CLICKABLE);
                lv_obj_add_event_cb(screen, [](lv_event_t* event) {
                    auto code = lv_event_get_code(event);
                    auto& app = Application::GetInstance();
                    if (code == LV_EVENT_PRESSED) {
                        app.NotifyLivenessTouchPressed();
                    } else if (code == LV_EVENT_CLICKED) {
                        app.NotifyLivenessTouchTap();
                    } else if (code == LV_EVENT_LONG_PRESSED) {
                        app.NotifyLivenessButtonLongPress("touch");
                    }
                }, LV_EVENT_ALL, nullptr);
            }
        }

        auto caps = LivenessEngine::GetInstance().GetCapabilities();
        caps.touch = true;
        LivenessEngine::GetInstance().SetCapabilities(caps);
        ESP_LOGI(TAG, "Touch controller initialized");
    }

    void InitializeBatteryMonitor() {
        battery_monitor_ = new AdcBatteryMonitor(
            BATTERY_ADC_UNIT,
            BATTERY_ADC_CHANNEL,
            BATTERY_UPPER_RESISTOR,
            BATTERY_LOWER_RESISTOR,
            BATTERY_CHARGING_PIN);
    }

    void InitializeButtons() {
        boot_button_.OnClick([this]() {
            auto& app = Application::GetInstance();
            app.NotifyLivenessButtonClick("boot");
            if (app.GetDeviceState() == kDeviceStateStarting) {
                EnterWifiConfigMode();
                return;
            }
            app.ToggleChatState();
        });

        key_button_.OnClick([this]() {
            auto& app = Application::GetInstance();
            app.NotifyLivenessButtonClick("key");
            app.ToggleChatState();
        });

        key_button_.OnLongPress([this]() {
            Application::GetInstance().NotifyLivenessButtonLongPress("key");
            EnterWifiConfigMode();
        });

#if CONFIG_USE_DEVICE_AEC
        key_button_.OnDoubleClick([this]() {
            auto& app = Application::GetInstance();
            app.NotifyLivenessButtonDoubleClick("key");
            if (app.GetDeviceState() == kDeviceStateIdle) {
                app.SetAecMode(app.GetAecMode() == kAecOff ? kAecOnDeviceSide : kAecOff);
            }
        });
#endif

        auto caps = LivenessEngine::GetInstance().GetCapabilities();
        caps.button = true;
        LivenessEngine::GetInstance().SetCapabilities(caps);
    }

    void InitializeTools() {
        auto& mcp_server = McpServer::GetInstance();
        mcp_server.AddTool("self.system.reconfigure_wifi",
            "Reboot the device and enter WiFi configuration mode.\n"
            "**CAUTION** You must ask the user to confirm this action.",
            PropertyList(), [this](const PropertyList& properties) {
                EnterWifiConfigMode();
                return true;
            });
    }

public:
    EchoEar2stBoard() :
        boot_button_(BOOT_BUTTON_GPIO),
        key_button_(KEY_BUTTON_GPIO) {
        InitializeI2c();
        InitializeSpi();
        InitializeDisplay();
        InitializeTouch();
        InitializeBatteryMonitor();
        InitializeButtons();
        InitializeTools();
        GetBacklight()->RestoreBrightness();
    }

    virtual AudioCodec* GetAudioCodec() override {
        static BoxAudioCodec audio_codec(
            i2c_bus_,
            AUDIO_INPUT_SAMPLE_RATE,
            AUDIO_OUTPUT_SAMPLE_RATE,
            AUDIO_I2S_GPIO_MCLK,
            AUDIO_I2S_GPIO_BCLK,
            AUDIO_I2S_GPIO_WS,
            AUDIO_I2S_GPIO_DOUT,
            AUDIO_I2S_GPIO_DIN,
            AUDIO_CODEC_PA_PIN,
            AUDIO_CODEC_ES8311_ADDR,
            AUDIO_CODEC_ES7210_ADDR,
            AUDIO_INPUT_REFERENCE);
        return &audio_codec;
    }

    virtual Display* GetDisplay() override {
        return display_;
    }

    virtual Backlight* GetBacklight() override {
        static PwmBacklight backlight(DISPLAY_BACKLIGHT_PIN, DISPLAY_BACKLIGHT_OUTPUT_INVERT);
        return &backlight;
    }

    virtual Led* GetLed() override {
        static GpioLed led(BUILTIN_LED_GPIO, 0, LEDC_TIMER_1, LEDC_CHANNEL_1);
        return &led;
    }

    virtual bool GetBatteryLevel(int& level, bool& charging, bool& discharging) override {
        if (battery_monitor_ == nullptr) {
            return false;
        }

        charging = battery_monitor_->IsCharging();
        discharging = battery_monitor_->IsDischarging();
        level = battery_monitor_->GetBatteryLevel();
        return true;
    }
};

DECLARE_BOARD(EchoEar2stBoard);
