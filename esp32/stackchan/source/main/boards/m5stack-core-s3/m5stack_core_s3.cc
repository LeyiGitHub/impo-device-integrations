#include "wifi_board.h"
#include "cores3_audio_codec.h"
#if CONFIG_RESPEAKER_REMOTE_MIC_BRIDGE
#include "codecs/remote_mic_audio_codec.h"
#endif
#include "display/lcd_display.h"
#include "application.h"
#include "assets.h"
#include "config.h"
#include "device_state_machine.h"
#include "device_shadow_registry.h"
#include "mcp_server.h"
#include "assets/lang_config.h"
#include "power_save_timer.h"
#include "i2c_device.h"
#include "axp2101.h"

#include <esp_log.h>
#include <cJSON.h>
#include <driver/uart.h>
#include <driver/i2c_master.h>
#include <esp_lcd_panel_io.h>
#include <esp_lcd_panel_ops.h>
#include <esp_lcd_ili9341.h>
#include <esp_timer.h>
#include "esp_video.h"

#include <algorithm>
#include <array>
#include <atomic>
#include <cmath>
#include <cstring>
#include <memory>
#include <string>

#define TAG "M5StackCoreS3Board"

class StackChanAvatarDisplay : public SpiLcdDisplay {
public:
    StackChanAvatarDisplay(esp_lcd_panel_io_handle_t panel_io, esp_lcd_panel_handle_t panel,
                           int width, int height, int offset_x, int offset_y,
                           bool mirror_x, bool mirror_y, bool swap_xy)
        : SpiLcdDisplay(panel_io, panel, width, height, offset_x, offset_y, mirror_x, mirror_y, swap_xy) {
        esp_timer_create_args_t timer_args = {
            .callback = [](void* arg) {
                static_cast<StackChanAvatarDisplay*>(arg)->TickAvatar();
            },
            .arg = this,
            .dispatch_method = ESP_TIMER_TASK,
            .name = "stackchan_avatar",
            .skip_unhandled_events = true,
        };
        ESP_ERROR_CHECK(esp_timer_create(&timer_args, &avatar_timer_));
    }

    ~StackChanAvatarDisplay() override {
        if (avatar_timer_ != nullptr) {
            esp_timer_stop(avatar_timer_);
            esp_timer_delete(avatar_timer_);
            avatar_timer_ = nullptr;
        }
    }

    void SetupUI() override {
        SpiLcdDisplay::SetupUI();

        if (!LoadAvatarAssets()) {
            ESP_LOGW(TAG, "StackChan avatar assets are not available; falling back to emoji display");
            return;
        }

        DisplayLockGuard lock(this);
        CreateAvatarLayer();
        avatar_ready_ = true;
        ApplyEmotionLocked();
        ESP_ERROR_CHECK(esp_timer_start_periodic(avatar_timer_, kAvatarTickUs));
    }

    void SetEmotion(const char* emotion) override {
        auto normalized = NormalizeEmotion(emotion);
        if (avatar_ready_ && normalized == current_emotion_) {
            return;
        }
        current_emotion_ = normalized;
        if (!avatar_ready_) {
            SpiLcdDisplay::SetEmotion(emotion);
            return;
        }

        DisplayLockGuard lock(this);
        ApplyEmotionLocked();
    }

    void SetStatus(const char* status) override {
        SpiLcdDisplay::SetStatus(status);

        bool speaking = status != nullptr && strcmp(status, Lang::Strings::SPEAKING) == 0;
        bool listening = status != nullptr && strcmp(status, Lang::Strings::LISTENING) == 0;
        if (!avatar_ready_) {
            avatar_speaking_ = speaking;
            avatar_listening_ = listening;
            return;
        }

        DisplayLockGuard lock(this);
        if (avatar_speaking_ == speaking && avatar_listening_ == listening) {
            return;
        }

        avatar_speaking_ = speaking;
        avatar_listening_ = listening;
        if (!avatar_speaking_) {
            mouth_energy_.store(0);
            SetAvatarImageSrcIfChanged(mouth_image_, IdleMouthImage(), last_mouth_src_);
        }
    }

    void SetMouthEnergy(int energy) override {
        if (energy < 0) {
            energy = 0;
        } else if (energy > 100) {
            energy = 100;
        }
        mouth_energy_.store(energy);
        last_mouth_energy_us_.store(esp_timer_get_time());
    }

    void SetPreviewImage(std::unique_ptr<LvglImage> image) override {
        SpiLcdDisplay::SetPreviewImage(std::move(image));
        if (avatar_ready_) {
            DisplayLockGuard lock(this);
            HideLegacyEmojiLocked();
        }
    }

private:
    static constexpr int64_t kAvatarTickUs = 80 * 1000;
    static constexpr int kBodyTickInterval = 11;
    static constexpr int kBlinkTickInterval = 45;
    static constexpr int kBlinkDurationTicks = 4;
    static constexpr int64_t kMouthEnergyStaleUs = 220 * 1000;
    static constexpr int kBodyWidth = 320;
    static constexpr int kBodyHeight = 240;
    static constexpr int kBodyStride = kBodyWidth * 2;
    static constexpr size_t kBodyRgb565Size = kBodyStride * kBodyHeight;
    static constexpr int kEyesX = 70;
    static constexpr int kEyesY = 98;
    static constexpr int kMouthX = 130;
    static constexpr int kMouthY = 153;

    lv_obj_t* avatar_layer_ = nullptr;
    lv_obj_t* body_image_ = nullptr;
    lv_obj_t* eyes_image_ = nullptr;
    lv_obj_t* mouth_image_ = nullptr;
    esp_timer_handle_t avatar_timer_ = nullptr;
    bool avatar_ready_ = false;
    bool avatar_speaking_ = false;
    bool avatar_listening_ = false;
    std::atomic<int> mouth_energy_{0};
    std::atomic<int64_t> last_mouth_energy_us_{0};
    std::string current_emotion_ = "neutral";
    int avatar_tick_ = 0;
    int body_frame_ = 0;
    int body_sequence_index_ = 0;
    const lv_img_dsc_t* last_body_src_ = nullptr;
    const lv_img_dsc_t* last_eyes_src_ = nullptr;
    const lv_img_dsc_t* last_mouth_src_ = nullptr;

    std::array<std::unique_ptr<LvglRawImage>, 3> body_images_;
    std::unique_ptr<LvglRawImage> eyes_neutral_;
    std::unique_ptr<LvglRawImage> eyes_happy_;
    std::unique_ptr<LvglRawImage> eyes_angry_;
    std::unique_ptr<LvglRawImage> eyes_sad_;
    std::unique_ptr<LvglRawImage> eyes_thinking_;
    std::unique_ptr<LvglRawImage> eyes_sleepy_;
    std::unique_ptr<LvglRawImage> eyes_laughing_;
    std::unique_ptr<LvglRawImage> eyes_loving_;
    std::unique_ptr<LvglRawImage> eyes_embarrassed_;
    std::unique_ptr<LvglRawImage> eyes_surprised_;
    std::unique_ptr<LvglRawImage> eyes_shocked_;
    std::unique_ptr<LvglRawImage> eyes_closed_;
    std::unique_ptr<LvglRawImage> mouth_closed_;
    std::unique_ptr<LvglRawImage> mouth_small_open_;
    std::unique_ptr<LvglRawImage> mouth_half_open_;

    bool LoadImage(const char* name, std::unique_ptr<LvglRawImage>& image, bool required = true) {
        void* ptr = nullptr;
        size_t size = 0;
        if (!Assets::GetInstance().GetAssetData(name, ptr, size)) {
            if (required) {
                ESP_LOGW(TAG, "StackChan avatar asset missing: %s", name);
            }
            return false;
        }
        image = std::make_unique<LvglRawImage>(ptr, size);
        return true;
    }

    bool LoadBodyImage(const char* raw_name, std::unique_ptr<LvglRawImage>& image, bool required = true) {
        void* ptr = nullptr;
        size_t size = 0;
        if (!Assets::GetInstance().GetAssetData(raw_name, ptr, size)) {
            if (required) {
                ESP_LOGW(TAG, "StackChan avatar raw body asset missing: %s", raw_name);
            }
            return false;
        }
        if (size != kBodyRgb565Size) {
            ESP_LOGW(TAG, "StackChan avatar raw body asset has invalid size: %s (%u)", raw_name, static_cast<unsigned>(size));
            return false;
        }
        image = std::make_unique<LvglRawImage>(
            ptr, size, kBodyWidth, kBodyHeight, kBodyStride, LV_COLOR_FORMAT_RGB565);
        return true;
    }

    bool LoadAvatarAssets() {
        bool ok = true;
        ok &= LoadBodyImage("custom_body_1.rgb565", body_images_[0]);
        LoadBodyImage("custom_body_2.rgb565", body_images_[1], false);
        LoadBodyImage("custom_body_3.rgb565", body_images_[2], false);
        ok &= LoadImage("custom_eyes_neutral.png", eyes_neutral_);
        LoadImage("custom_eyes_happy.png", eyes_happy_, false);
        LoadImage("custom_eyes_angry.png", eyes_angry_, false);
        LoadImage("custom_eyes_sad.png", eyes_sad_, false);
        LoadImage("custom_eyes_thinking.png", eyes_thinking_, false);
        LoadImage("custom_eyes_sleepy.png", eyes_sleepy_, false);
        LoadImage("custom_eyes_laughing.png", eyes_laughing_, false);
        LoadImage("custom_eyes_loving.png", eyes_loving_, false);
        LoadImage("custom_eyes_embarrassed.png", eyes_embarrassed_, false);
        LoadImage("custom_eyes_surprised.png", eyes_surprised_, false);
        LoadImage("custom_eyes_shocked.png", eyes_shocked_, false);
        LoadImage("custom_eyes_closed.png", eyes_closed_, false);
        ok &= LoadImage("custom_mouth_closed.png", mouth_closed_);
        LoadImage("custom_mouth_small_open.png", mouth_small_open_, false);
        LoadImage("custom_mouth_half_open.png", mouth_half_open_, false);
        return ok;
    }

    void CreateAvatarLayer() {
        auto screen = lv_screen_active();
        avatar_layer_ = lv_obj_create(screen);
        lv_obj_set_size(avatar_layer_, width_, height_);
        lv_obj_set_style_radius(avatar_layer_, 0, 0);
        lv_obj_set_style_pad_all(avatar_layer_, 0, 0);
        lv_obj_set_style_border_width(avatar_layer_, 0, 0);
        lv_obj_set_style_bg_opa(avatar_layer_, LV_OPA_TRANSP, 0);
        lv_obj_set_scrollbar_mode(avatar_layer_, LV_SCROLLBAR_MODE_OFF);
        lv_obj_align(avatar_layer_, LV_ALIGN_CENTER, 0, 0);

        body_image_ = lv_image_create(avatar_layer_);
        lv_obj_set_pos(body_image_, 0, 0);

        eyes_image_ = lv_image_create(avatar_layer_);
        lv_obj_set_pos(eyes_image_, kEyesX, kEyesY);

        mouth_image_ = lv_image_create(avatar_layer_);
        lv_obj_set_pos(mouth_image_, kMouthX, kMouthY);

        lv_obj_move_to_index(avatar_layer_, 1);
        HideLegacyEmojiLocked();
    }

    void HideLegacyEmojiLocked() {
        if (emoji_box_ != nullptr) {
            lv_obj_add_flag(emoji_box_, LV_OBJ_FLAG_HIDDEN);
        }
        if (emoji_label_ != nullptr) {
            lv_obj_add_flag(emoji_label_, LV_OBJ_FLAG_HIDDEN);
        }
        if (emoji_image_ != nullptr) {
            lv_obj_add_flag(emoji_image_, LV_OBJ_FLAG_HIDDEN);
        }
    }

    const LvglRawImage* BodyImageForFrame() const {
        auto& image = body_images_[body_frame_];
        return image ? image.get() : body_images_[0].get();
    }

    const LvglRawImage* EyeImageForEmotion() const {
        if (current_emotion_ == "happy") {
            return eyes_happy_ ? eyes_happy_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "laughing") {
            return eyes_laughing_ ? eyes_laughing_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "loving") {
            return eyes_loving_ ? eyes_loving_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "angry") {
            return eyes_angry_ ? eyes_angry_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "sad") {
            return eyes_sad_ ? eyes_sad_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "thinking") {
            return eyes_thinking_ ? eyes_thinking_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "sleepy") {
            return eyes_sleepy_ ? eyes_sleepy_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "embarrassed") {
            return eyes_embarrassed_ ? eyes_embarrassed_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "surprised") {
            return eyes_surprised_ ? eyes_surprised_.get() : eyes_neutral_.get();
        }
        if (current_emotion_ == "shocked") {
            return eyes_shocked_ ? eyes_shocked_.get() : eyes_neutral_.get();
        }
        return eyes_neutral_.get();
    }

    const LvglRawImage* IdleMouthImage() const {
        return mouth_closed_.get();
    }

    const LvglRawImage* EnergyMouthImage() {
        int64_t last_energy_us = last_mouth_energy_us_.load();
        int energy = 0;
        if (last_energy_us > 0 && esp_timer_get_time() - last_energy_us <= kMouthEnergyStaleUs) {
            energy = mouth_energy_.load();
        }
        if (energy < 10) {
            return mouth_closed_.get();
        }
        if (energy < 40) {
            return mouth_small_open_ ? mouth_small_open_.get() : mouth_closed_.get();
        }
        return mouth_half_open_ ? mouth_half_open_.get() : mouth_closed_.get();
    }

    bool CanBlinkForCurrentEmotion() const {
        return current_emotion_ != "happy" &&
               current_emotion_ != "laughing" &&
               eyes_closed_ != nullptr;
    }

    const LvglRawImage* BlinkEyeImageForPhase(int blink_phase) const {
        if (blink_phase == 0 || blink_phase == kBlinkDurationTicks - 1) {
            return eyes_sleepy_ ? eyes_sleepy_.get() : EyeImageForEmotion();
        }
        return eyes_closed_.get();
    }

    void SetAvatarImageSrcIfChanged(lv_obj_t* object,
                                    const LvglRawImage* image,
                                    const lv_img_dsc_t*& last_src) {
        if (object == nullptr || image == nullptr) {
            return;
        }
        auto src = image->image_dsc();
        if (src == last_src) {
            return;
        }
        lv_image_set_src(object, src);
        last_src = src;
    }

    void ApplyEmotionLocked() {
        HideLegacyEmojiLocked();
        SetAvatarImageSrcIfChanged(body_image_, BodyImageForFrame(), last_body_src_);
        SetAvatarImageSrcIfChanged(eyes_image_, EyeImageForEmotion(), last_eyes_src_);
        SetAvatarImageSrcIfChanged(mouth_image_, IdleMouthImage(), last_mouth_src_);
    }

    void TickAvatar() {
        if (!avatar_ready_) {
            return;
        }

        DisplayLockGuard lock(this);

        avatar_tick_++;
        if (ShouldAnimateBody() && body_image_ != nullptr && avatar_tick_ % kBodyTickInterval == 0) {
            static constexpr int kBodySequence[] = {0, 1, 2, 1};
            body_sequence_index_ = (body_sequence_index_ + 1) % 4;
            body_frame_ = kBodySequence[body_sequence_index_];
            SetAvatarImageSrcIfChanged(body_image_, BodyImageForFrame(), last_body_src_);
        }

        if (mouth_image_ != nullptr) {
            SetAvatarImageSrcIfChanged(
                mouth_image_,
                avatar_speaking_ ? EnergyMouthImage() : IdleMouthImage(),
                last_mouth_src_);
        }

        if (eyes_image_ != nullptr) {
            int blink_phase = avatar_tick_ % kBlinkTickInterval;
            bool blink = CanBlinkForCurrentEmotion() && !avatar_speaking_ && blink_phase < kBlinkDurationTicks;
            SetAvatarImageSrcIfChanged(
                eyes_image_,
                blink ? BlinkEyeImageForPhase(blink_phase) : EyeImageForEmotion(),
                last_eyes_src_);
        }
    }

    bool ShouldAnimateBody() const {
        return !avatar_speaking_ && !avatar_listening_;
    }

    std::string NormalizeEmotion(const char* emotion) const {
        if (emotion == nullptr || emotion[0] == '\0') {
            return "neutral";
        }
        if (strcmp(emotion, "happy") == 0 ||
            strcmp(emotion, "confident") == 0 ||
            strcmp(emotion, "delicious") == 0) {
            return "happy";
        }
        if (strcmp(emotion, "laughing") == 0 ||
            strcmp(emotion, "funny") == 0 ||
            strcmp(emotion, "silly") == 0) {
            return "laughing";
        }
        if (strcmp(emotion, "loving") == 0 || strcmp(emotion, "kissy") == 0) {
            return "loving";
        }
        if (strcmp(emotion, "angry") == 0) {
            return "angry";
        }
        if (strcmp(emotion, "sad") == 0 || strcmp(emotion, "crying") == 0) {
            return "sad";
        }
        if (strcmp(emotion, "sleepy") == 0 || strcmp(emotion, "relaxed") == 0) {
            return "sleepy";
        }
        if (strcmp(emotion, "doubt") == 0 || strcmp(emotion, "doubtful") == 0 ||
            strcmp(emotion, "thinking") == 0 ||
            strcmp(emotion, "curious") == 0) {
            return "thinking";
        }
        if (strcmp(emotion, "embarrassed") == 0 || strcmp(emotion, "confused") == 0) {
            return "embarrassed";
        }
        if (strcmp(emotion, "surprised") == 0) {
            return "surprised";
        }
        if (strcmp(emotion, "shocked") == 0) {
            return "shocked";
        }
        return "neutral";
    }
};

class Pmic : public Axp2101 {
public:
    // Power Init
    Pmic(i2c_master_bus_handle_t i2c_bus, uint8_t addr) : Axp2101(i2c_bus, addr) {
        uint8_t data = ReadReg(0x90);
        data |= 0b10110100;
        WriteReg(0x90, data);
        WriteReg(0x92, 0x0D); // ALDO1 / AW88298 PA PVDD / 1.8V
        WriteReg(0x93, 0x1C); // ALDO2 / audio codec / 3.3V
        WriteReg(0x99, (0b11110 - 5));
        WriteReg(0x97, (0b11110 - 2));
        WriteReg(0x69, 0b00110101);
        WriteReg(0x30, 0b111111);
        WriteReg(0x90, 0xBF);
        WriteReg(0x94, 33 - 5);
        WriteReg(0x95, 33 - 5);
    }

    void SetBrightness(uint8_t brightness) {
        brightness = ((brightness + 641) >> 5);
        WriteReg(0x99, brightness);
    }
};

class CustomBacklight : public Backlight {
public:
    CustomBacklight(Pmic *pmic) : pmic_(pmic) {}

    void SetBrightnessImpl(uint8_t brightness) override {
        pmic_->SetBrightness(target_brightness_);
        brightness_ = target_brightness_;
    }

private:
    Pmic *pmic_;
};

class Aw9523 : public I2cDevice {
public:
    // Exanpd IO Init
    Aw9523(i2c_master_bus_handle_t i2c_bus, uint8_t addr) : I2cDevice(i2c_bus, addr) {
        WriteReg(0x02, 0b00000111);  // P0
        WriteReg(0x03, 0b10001111);  // P1
        WriteReg(0x04, 0b00011000);  // CONFIG_P0
        WriteReg(0x05, 0b00001100);  // CONFIG_P1
        WriteReg(0x11, 0b00010000);  // GCR P0 port is Push-Pull mode.
        WriteReg(0x12, 0b11111111);  // LEDMODE_P0
        WriteReg(0x13, 0b11111111);  // LEDMODE_P1
    }

    void ResetAw88298() {
        ESP_LOGI(TAG, "Reset AW88298");
        WriteReg(0x02, 0b00000011);
        vTaskDelay(pdMS_TO_TICKS(10));
        WriteReg(0x02, 0b00000111);
        vTaskDelay(pdMS_TO_TICKS(50));
    }

    void ResetIli9342() {
        ESP_LOGI(TAG, "Reset IlI9342");
        WriteReg(0x03, 0b10000001);
        vTaskDelay(pdMS_TO_TICKS(20));
        WriteReg(0x03, 0b10000011);
        vTaskDelay(pdMS_TO_TICKS(10));
    }
};

class Ft6336 : public I2cDevice {
public:
    struct TouchPoint_t {
        int num = 0;
        int x = -1;
        int y = -1;
    };
    
    Ft6336(i2c_master_bus_handle_t i2c_bus, uint8_t addr) : I2cDevice(i2c_bus, addr) {
        uint8_t chip_id = ReadReg(0xA3);
        ESP_LOGI(TAG, "Get chip ID: 0x%02X", chip_id);
        read_buffer_ = new uint8_t[6];
    }

    ~Ft6336() {
        delete[] read_buffer_;
    }

    void UpdateTouchPoint() {
        ReadRegs(0x02, read_buffer_, 6);
        tp_.num = read_buffer_[0] & 0x0F;
        tp_.x = ((read_buffer_[1] & 0x0F) << 8) | read_buffer_[2];
        tp_.y = ((read_buffer_[3] & 0x0F) << 8) | read_buffer_[4];
    }

    inline const TouchPoint_t& GetTouchPoint() {
        return tp_;
    }

private:
    uint8_t* read_buffer_ = nullptr;
    TouchPoint_t tp_;
};

class Si12tBackTouchPanel {
public:
    static constexpr uint8_t kAddress = 0x68;
    static constexpr int kChannelCount = 3;

    explicit Si12tBackTouchPanel(i2c_master_bus_handle_t i2c_bus) {
        i2c_device_config_t cfg = {
            .dev_addr_length = I2C_ADDR_BIT_LEN_7,
            .device_address = kAddress,
            .scl_speed_hz = 100 * 1000,
            .scl_wait_us = 0,
            .flags = {
                .disable_ack_check = 0,
            },
        };
        esp_err_t err = i2c_master_bus_add_device(i2c_bus, &cfg, &i2c_device_);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "Si12T back touch add device failed: %s", esp_err_to_name(err));
            return;
        }
        available_ = Configure();
        if (available_) {
            ESP_LOGI(TAG, "Si12T back touch ready at 0x%02x", kAddress);
        }
    }

    bool IsAvailable() const {
        return available_;
    }

    bool Sample(std::array<uint8_t, kChannelCount>& sample) {
        if (!available_) {
            return false;
        }
        uint8_t value = 0;
        if (!ReadReg(kRegOutput1, value)) {
            return false;
        }
        for (int i = 0; i < kChannelCount; ++i) {
            sample[i] = (value >> (i * 2)) & 0x03;
        }
        return true;
    }

private:
    static constexpr uint8_t kRegSensitivityStart = 0x02;
    static constexpr uint8_t kRegConfig = 0x08;
    static constexpr uint8_t kRegControl = 0x09;
    static constexpr uint8_t kRegRefReset1 = 0x0a;
    static constexpr uint8_t kRegRefReset2 = 0x0b;
    static constexpr uint8_t kRegChannelHold1 = 0x0c;
    static constexpr uint8_t kRegChannelHold2 = 0x0d;
    static constexpr uint8_t kRegCalHold1 = 0x0e;
    static constexpr uint8_t kRegCalHold2 = 0x0f;
    static constexpr uint8_t kRegOutput1 = 0x10;

    bool Configure() {
        if (i2c_device_ == nullptr) {
            return false;
        }
        if (!WriteReg(kRegRefReset1, 0x00) ||
            !WriteReg(kRegRefReset2, 0x00) ||
            !WriteReg(kRegChannelHold1, 0x00) ||
            !WriteReg(kRegChannelHold2, 0x00) ||
            !WriteReg(kRegCalHold1, 0x00) ||
            !WriteReg(kRegCalHold2, 0x00) ||
            !WriteReg(kRegControl, 0x0f) ||
            !WriteReg(kRegControl, 0x07) ||
            !WriteReg(kRegConfig, 0x22)) {
            return false;
        }

        for (uint8_t reg = kRegSensitivityStart; reg < kRegSensitivityStart + 5; ++reg) {
            if (!WriteReg(reg, 0x33)) {
                return false;
            }
        }
        return WriteReg(kRegControl, 0x03);
    }

    bool WriteReg(uint8_t reg, uint8_t value) {
        uint8_t buffer[2] = {reg, value};
        esp_err_t err = i2c_master_transmit(i2c_device_, buffer, sizeof(buffer), 100);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "Si12T write failed: reg=0x%02x err=%s", reg, esp_err_to_name(err));
            return false;
        }
        return true;
    }

    bool ReadReg(uint8_t reg, uint8_t& value) {
        esp_err_t err = i2c_master_transmit_receive(i2c_device_, &reg, 1, &value, 1, 100);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "Si12T read failed: reg=0x%02x err=%s", reg, esp_err_to_name(err));
            return false;
        }
        return true;
    }

    i2c_master_dev_handle_t i2c_device_ = nullptr;
    bool available_ = false;
};

class StackChanBodyPower {
public:
    explicit StackChanBodyPower(i2c_master_bus_handle_t i2c_bus) : i2c_bus_(i2c_bus) {
        enabled_ = AddDevice(0x6F) || AddDevice(0x71);
        if (!enabled_) {
            ESP_LOGW(TAG, "StackChan body IO expander not found; head servos may stay powered off");
            return;
        }
    }

    bool EnableServoPower() {
        if (!enabled_) {
            return false;
        }
        SetDirection(0, true);
        SetPullUp(0);
        DigitalWrite(0, true);
        vTaskDelay(pdMS_TO_TICKS(200));
        ESP_LOGI(TAG, "StackChan servo power enabled through PY32 IO expander");
        return true;
    }

    bool IsEnabled() const {
        return enabled_;
    }

private:
    bool AddDevice(uint8_t address) {
        i2c_device_config_t cfg = {
            .dev_addr_length = I2C_ADDR_BIT_LEN_7,
            .device_address = address,
            .scl_speed_hz = 100 * 1000,
            .scl_wait_us = 0,
            .flags = {
                .disable_ack_check = 0,
            },
        };
        i2c_master_dev_handle_t device = nullptr;
        esp_err_t err = i2c_master_bus_add_device(i2c_bus_, &cfg, &device);
        if (err != ESP_OK) {
            return false;
        }
        uint8_t reg = 0x02;
        uint8_t version = 0;
        err = i2c_master_transmit_receive(device, &reg, 1, &version, 1, 100);
        if (err != ESP_OK || version == 0 || version == 0xFF) {
            i2c_master_bus_rm_device(device);
            return false;
        }
        i2c_device_ = device;
        ESP_LOGI(TAG, "StackChan body IO expander found at 0x%02x, version=%u", address, version);
        return true;
    }

    uint8_t ReadReg(uint8_t reg) {
        uint8_t value = 0;
        esp_err_t err = i2c_master_transmit_receive(i2c_device_, &reg, 1, &value, 1, 100);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "StackChan IO expander read failed: reg=0x%02x err=%s", reg, esp_err_to_name(err));
        }
        return value;
    }

    void WriteReg(uint8_t reg, uint8_t value) {
        uint8_t buffer[2] = {reg, value};
        esp_err_t err = i2c_master_transmit(i2c_device_, buffer, sizeof(buffer), 100);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "StackChan IO expander write failed: reg=0x%02x err=%s", reg, esp_err_to_name(err));
        }
    }

    void WriteBit(uint8_t reg_l, uint8_t reg_h, uint8_t pin, bool value) {
        uint8_t reg = pin < 8 ? reg_l : reg_h;
        uint8_t mask = 1 << (pin < 8 ? pin : pin - 8);
        uint8_t reg_value = ReadReg(reg);
        reg_value = value ? (reg_value | mask) : (reg_value & ~mask);
        WriteReg(reg, reg_value);
    }

    void SetDirection(uint8_t pin, bool output) {
        WriteBit(0x03, 0x04, pin, output);
    }

    void SetPullUp(uint8_t pin) {
        WriteBit(0x0B, 0x0C, pin, false);
        WriteBit(0x09, 0x0A, pin, true);
    }

    void DigitalWrite(uint8_t pin, bool level) {
        WriteBit(0x05, 0x06, pin, level);
    }

    i2c_master_bus_handle_t i2c_bus_;
    i2c_master_dev_handle_t i2c_device_ = nullptr;
    bool enabled_ = false;
};

class StackChanHeadMotion {
public:
    explicit StackChanHeadMotion(i2c_master_bus_handle_t i2c_bus)
        : i2c_bus_(i2c_bus) {
    }

    ~StackChanHeadMotion() {
        delete body_power_;
    }

    bool EnsureReady() {
        if (enabled_) {
            return true;
        }
        if (initialization_failed_) {
            return false;
        }
        if (body_power_ == nullptr) {
            body_power_ = new StackChanBodyPower(i2c_bus_);
            body_power_->EnableServoPower();
        }
        uart_config_t uart_config = {
            .baud_rate = STACK_CHAN_SERVO_BAUD_RATE,
            .data_bits = UART_DATA_8_BITS,
            .parity = UART_PARITY_DISABLE,
            .stop_bits = UART_STOP_BITS_1,
            .flow_ctrl = UART_HW_FLOWCTRL_DISABLE,
            .rx_flow_ctrl_thresh = 0,
            .source_clk = UART_SCLK_DEFAULT,
            .flags = {
                .allow_pd = 0,
                .backup_before_sleep = 0,
            },
        };
        ESP_ERROR_CHECK(uart_param_config(STACK_CHAN_SERVO_UART_NUM, &uart_config));
        ESP_ERROR_CHECK(uart_set_pin(
            STACK_CHAN_SERVO_UART_NUM,
            STACK_CHAN_SERVO_TX_PIN,
            STACK_CHAN_SERVO_RX_PIN,
            UART_PIN_NO_CHANGE,
            UART_PIN_NO_CHANGE));
        esp_err_t err = uart_driver_install(STACK_CHAN_SERVO_UART_NUM, 512, 512, 0, nullptr, 0);
        if (err != ESP_OK && err != ESP_ERR_INVALID_STATE) {
            ESP_LOGE(TAG, "StackChan servo UART init failed: %s", esp_err_to_name(err));
            initialization_failed_ = true;
            return false;
        }
        enabled_ = true;
        SetPositionMode(STACK_CHAN_SERVO_PAN_ID);
        SetPositionMode(STACK_CHAN_SERVO_TILT_ID);
        EnableTorque(STACK_CHAN_SERVO_PAN_ID, true);
        EnableTorque(STACK_CHAN_SERVO_TILT_ID, true);
        ESP_LOGI(TAG, "StackChan head motion ready on UART%d tx=%d rx=%d",
            STACK_CHAN_SERVO_UART_NUM, STACK_CHAN_SERVO_TX_PIN, STACK_CHAN_SERVO_RX_PIN);
        return true;
    }

    bool IsEnabled() const {
        return enabled_;
    }

    int current_pan() const {
        return current_pan_;
    }

    int current_tilt() const {
        return current_tilt_;
    }

    std::string StatusText() const {
        if (!enabled_) {
            return initialization_failed_ ? "StackChan head motion is not available." : "StackChan head motion is not initialized yet.";
        }
        if (body_power_ == nullptr || !body_power_->IsEnabled()) {
            return "StackChan head motion is ready, but body power expander was not detected.";
        }
        return "StackChan head motion is ready.";
    }

    bool Home(int speed_ms) {
        return LookAt(STACK_CHAN_SERVO_PAN_CENTER, STACK_CHAN_SERVO_TILT_CENTER, speed_ms);
    }

    bool LookAt(int pan, int tilt, int speed_ms) {
        if (!EnsureReady()) {
            return false;
        }
        pan = ClampPan(pan);
        tilt = ClampTilt(tilt);
        WriteServo(STACK_CHAN_SERVO_PAN_ID, PanToPosition(pan), speed_ms);
        WriteServo(STACK_CHAN_SERVO_TILT_ID, TiltToPosition(tilt), speed_ms);
        current_pan_ = pan;
        current_tilt_ = tilt;
        return true;
    }

    bool SetServo(const std::string& axis, int angle, int speed_ms) {
        if (!EnsureReady()) {
            return false;
        }
        if (axis == "pan") {
            return LookAt(ClampPan(angle), current_tilt_, speed_ms);
        }
        if (axis == "tilt") {
            return LookAt(current_pan_, ClampTilt(angle), speed_ms);
        }
        return false;
    }

    bool Nod(int times, int speed_ms, int amplitude) {
        if (!EnsureReady()) {
            return false;
        }
        times = std::min(std::max(times, 1), 3);
        speed_ms = std::min(std::max(speed_ms, 100), 1000);
        amplitude = std::min(std::max(amplitude, 5), 45);

        int center_pan = current_pan_;
        int center_tilt = current_tilt_;
        for (int i = 0; i < times; ++i) {
            LookAt(center_pan, center_tilt + amplitude, speed_ms);
            LookAt(center_pan, center_tilt - amplitude, speed_ms);
        }
        LookAt(center_pan, center_tilt, speed_ms);
        return true;
    }

    bool ShakeHead(int times, int speed_ms, int amplitude) {
        if (!EnsureReady()) {
            return false;
        }
        times = std::min(std::max(times, 1), 3);
        speed_ms = std::min(std::max(speed_ms, 100), 1000);
        amplitude = std::min(std::max(amplitude, 5), 45);

        int center_pan = current_pan_;
        int center_tilt = current_tilt_;
        for (int i = 0; i < times; ++i) {
            LookAt(center_pan - amplitude, center_tilt, speed_ms);
            LookAt(center_pan + amplitude, center_tilt, speed_ms);
        }
        LookAt(center_pan, center_tilt, speed_ms);
        return true;
    }

    bool SearchPerson(int pan, int tilt, int span, int speed_ms) {
        if (!EnsureReady()) {
            return false;
        }
        pan = ClampPan(pan);
        tilt = ClampTilt(tilt);
        span = std::min(std::max(span, 8), 64);
        speed_ms = std::min(std::max(speed_ms, 120), 1000);

        ESP_LOGI(TAG,
            "StackChan search person acquire: pan=%d tilt=%d span=%d speed=%d",
            pan, tilt, span, speed_ms);

        LookAt(pan, tilt, speed_ms);
        return true;
    }

private:
    static constexpr uint8_t INST_WRITE = 0x03;
    static constexpr uint8_t ADDR_TORQUE_ENABLE = 40;
    static constexpr uint8_t ADDR_MIN_ANGLE_LIMIT = 9;
    static constexpr uint8_t ADDR_MAX_ANGLE_LIMIT = 11;
    static constexpr uint8_t ADDR_GOAL_POSITION = 42;

    int ClampPan(int angle) const {
        return std::min(std::max(angle, STACK_CHAN_SERVO_PAN_MIN_ANGLE), STACK_CHAN_SERVO_PAN_MAX_ANGLE);
    }

    int ClampTilt(int angle) const {
        return std::min(std::max(angle, STACK_CHAN_SERVO_TILT_MIN_ANGLE), STACK_CHAN_SERVO_TILT_MAX_ANGLE);
    }

    uint16_t PanToPosition(int angle) const {
        int raw = STACK_CHAN_SERVO_PAN_ZERO_POS + angle * 16 / 5;
        return static_cast<uint16_t>(std::min(std::max(raw, 0), 1000));
    }

    uint16_t TiltToPosition(int angle) const {
        int raw = STACK_CHAN_SERVO_TILT_ZERO_POS + angle * 16 / 5;
        return static_cast<uint16_t>(std::min(std::max(raw, 0), 1000));
    }

    void WriteU16(uint8_t* buffer, uint16_t value) {
        buffer[0] = value >> 8;
        buffer[1] = value & 0xFF;
    }

    bool ReadAck(uint8_t expected_id) {
        uint8_t byte = 0;
        int header = 0;
        int64_t deadline = esp_timer_get_time() + 20 * 1000;
        while (esp_timer_get_time() < deadline) {
            if (uart_read_bytes(STACK_CHAN_SERVO_UART_NUM, &byte, 1, pdMS_TO_TICKS(2)) != 1) {
                continue;
            }
            if (byte == 0xFF) {
                header++;
                if (header == 2) {
                    break;
                }
            } else {
                header = 0;
            }
        }
        if (header != 2) {
            return false;
        }

        uint8_t response[4] = {};
        if (uart_read_bytes(STACK_CHAN_SERVO_UART_NUM, response, sizeof(response), pdMS_TO_TICKS(20)) != sizeof(response)) {
            return false;
        }
        uint8_t checksum = ~(response[0] + response[1] + response[2]);
        if (response[0] != expected_id || response[1] != 2 || response[3] != checksum) {
            ESP_LOGW(TAG, "StackChan servo ack invalid: expected=%u got_id=%u len=%u status=%u",
                expected_id, response[0], response[1], response[2]);
            return false;
        }
        return response[2] == 0;
    }

    bool WriteRegister(uint8_t id, uint8_t address, const uint8_t* data, uint8_t length) {
        if (length > 16) {
            return false;
        }
        uint8_t packet[24] = {0xFF, 0xFF, id, static_cast<uint8_t>(length + 3), INST_WRITE, address};
        std::memcpy(packet + 6, data, length);
        uint8_t checksum = id + packet[3] + INST_WRITE + address;
        for (uint8_t i = 0; i < length; ++i) {
            checksum += data[i];
        }
        packet[6 + length] = ~checksum;
        uart_flush_input(STACK_CHAN_SERVO_UART_NUM);
        int written = uart_write_bytes(STACK_CHAN_SERVO_UART_NUM, packet, 7 + length);
        uart_wait_tx_done(STACK_CHAN_SERVO_UART_NUM, pdMS_TO_TICKS(100));
        if (written != 7 + length) {
            ESP_LOGW(TAG, "StackChan servo write incomplete: id=%u written=%d expected=%u", id, written, 7 + length);
            return false;
        }
        bool ack = ReadAck(id);
        if (!ack) {
            ESP_LOGW(TAG, "StackChan servo write has no clean ack: id=%u addr=%u len=%u", id, address, length);
        }
        return true;
    }

    void SetPositionMode(uint8_t id) {
        uint8_t min_angle[2];
        uint8_t max_angle[2];
        WriteU16(min_angle, 0);
        WriteU16(max_angle, 1000);
        WriteRegister(id, ADDR_MIN_ANGLE_LIMIT, min_angle, sizeof(min_angle));
        WriteRegister(id, ADDR_MAX_ANGLE_LIMIT, max_angle, sizeof(max_angle));
    }

    void EnableTorque(uint8_t id, bool enabled) {
        uint8_t value = enabled ? 1 : 0;
        WriteRegister(id, ADDR_TORQUE_ENABLE, &value, 1);
    }

    bool WriteServo(uint8_t id, uint16_t position, int speed_ms) {
        uint16_t move_time = static_cast<uint16_t>(std::min(std::max(speed_ms, 20), 2000));
        uint8_t buffer[6];
        ESP_LOGI(TAG, "StackChan servo write: id=%u position=%u move_time=%u", id, position, move_time);
        WriteU16(buffer, position);
        WriteU16(buffer + 2, move_time);
        WriteU16(buffer + 4, 0);
        return WriteRegister(id, ADDR_GOAL_POSITION, buffer, sizeof(buffer));
    }

    i2c_master_bus_handle_t i2c_bus_;
    StackChanBodyPower* body_power_ = nullptr;
    bool enabled_ = false;
    bool initialization_failed_ = false;
    int current_pan_ = STACK_CHAN_SERVO_PAN_CENTER;
    int current_tilt_ = STACK_CHAN_SERVO_TILT_CENTER;
};

class M5StackCoreS3Board : public WifiBoard {
private:
    i2c_master_bus_handle_t i2c_bus_;
    Pmic* pmic_;
    Aw9523* aw9523_;
    Ft6336* ft6336_;
    Si12tBackTouchPanel* back_touch_panel_ = nullptr;
    LcdDisplay* display_;
    EspVideo* camera_;
    StackChanHeadMotion* head_motion_;
    esp_timer_handle_t touchpad_timer_;
    esp_timer_handle_t back_touch_timer_ = nullptr;
    PowerSaveTimer* power_save_timer_;
    bool performance_running_ = false;
    bool visual_attention_running_ = false;
    bool back_touch_was_touched_ = false;
    bool back_touch_swiping_ = false;
    int back_touch_start_position_ = 0;
    int64_t back_touch_start_ms_ = 0;
    std::atomic_bool back_touch_feedback_running_{false};
    std::atomic_bool wake_word_head_lift_running_{false};
    int64_t last_visual_attention_log_ms_ = 0;
    std::string performance_style_ = "sing_and_dance";

    static constexpr int kVisualAttentionProbeIntervalMs = 1200;
    static constexpr int kVisualAttentionInitialDelayMs = 2500;
    static constexpr int64_t kVisualAttentionLogIntervalMs = 5000;
    static constexpr int kBackTouchThreshold = 1;
    static constexpr int kBackTouchSwipeThreshold = 40;
    static constexpr int64_t kBackTouchTapThresholdMs = 700;
    static constexpr int kWakeWordHeadLiftTilt = 52;
    static constexpr int kWakeWordHeadLiftSpeedMs = 180;

    enum class BackTouchGesture {
        Pressed,
        Tap,
        ForwardSwipe,
        BackwardSwipe,
    };

    struct BackTouchFeedbackArgs {
        M5StackCoreS3Board* board;
        BackTouchGesture gesture;
    };

    void InitializePowerSaveTimer() {
        power_save_timer_ = new PowerSaveTimer(-1, 60, 300);
        power_save_timer_->OnEnterSleepMode([this]() {
            GetDisplay()->SetPowerSaveMode(true);
            GetBacklight()->SetBrightness(10);
        });
        power_save_timer_->OnExitSleepMode([this]() {
            GetDisplay()->SetPowerSaveMode(false);
            GetBacklight()->RestoreBrightness();
        });
        power_save_timer_->OnShutdownRequest([this]() {
            pmic_->PowerOff();
        });
        // PhoneClaw keeps CoreS3 as an always-visible companion; do not auto-dim or auto-shutdown.
    }

    void InitializeI2c() {
        // Initialize I2C peripheral
        i2c_master_bus_config_t i2c_bus_cfg = {
            .i2c_port = (i2c_port_t)1,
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

    void I2cDetect() {
        uint8_t address;
        printf("     0  1  2  3  4  5  6  7  8  9  a  b  c  d  e  f\r\n");
        for (int i = 0; i < 128; i += 16) {
            printf("%02x: ", i);
            for (int j = 0; j < 16; j++) {
                fflush(stdout);
                address = i + j;
                esp_err_t ret = i2c_master_probe(i2c_bus_, address, pdMS_TO_TICKS(200));
                if (ret == ESP_OK) {
                    printf("%02x ", address);
                } else if (ret == ESP_ERR_TIMEOUT) {
                    printf("UU ");
                } else {
                    printf("-- ");
                }
            }
            printf("\r\n");
        }
    }

    void InitializeAxp2101() {
        ESP_LOGI(TAG, "Init AXP2101");
        pmic_ = new Pmic(i2c_bus_, 0x34);
    }

    void InitializeAw9523() {
        ESP_LOGI(TAG, "Init AW9523");
        aw9523_ = new Aw9523(i2c_bus_, 0x58);
        vTaskDelay(pdMS_TO_TICKS(50));
    }

    void PollTouchpad() {
        static bool was_touched = false;
        static int64_t touch_start_time = 0;
        const int64_t TOUCH_THRESHOLD_MS = 500;  // 触摸时长阈值，超过500ms视为长按
        
        ft6336_->UpdateTouchPoint();
        auto& touch_point = ft6336_->GetTouchPoint();
        
        // 检测触摸开始
        if (touch_point.num > 0 && !was_touched) {
            was_touched = true;
            touch_start_time = esp_timer_get_time() / 1000; // 转换为毫秒
            Application::GetInstance().NotifyLivenessTouchPressed();
        } 
        // 检测触摸释放
        else if (touch_point.num == 0 && was_touched) {
            was_touched = false;
            int64_t touch_duration = (esp_timer_get_time() / 1000) - touch_start_time;
            
            // 只有短触才触发
            if (touch_duration < TOUCH_THRESHOLD_MS) {
                auto& app = Application::GetInstance();
                if (app.GetDeviceState() == kDeviceStateStarting) {
                    EnterWifiConfigMode();
                    return;
                }
                app.NotifyLivenessTouchTap();
                app.ToggleChatState();
            }
        }
    }

    void InitializeFt6336TouchPad() {
        ESP_LOGI(TAG, "Init FT6336");
        ft6336_ = new Ft6336(i2c_bus_, 0x38);
        
        // 创建定时器，20ms 间隔
        esp_timer_create_args_t timer_args = {
            .callback = [](void* arg) {
                M5StackCoreS3Board* board = (M5StackCoreS3Board*)arg;
                board->PollTouchpad();
            },
            .arg = this,
            .dispatch_method = ESP_TIMER_TASK,
            .name = "touchpad_timer",
            .skip_unhandled_events = true,
        };
        
        ESP_ERROR_CHECK(esp_timer_create(&timer_args, &touchpad_timer_));
        ESP_ERROR_CHECK(esp_timer_start_periodic(touchpad_timer_, 20 * 1000));
    }

    bool IsBackTouched(const std::array<uint8_t, Si12tBackTouchPanel::kChannelCount>& sample) const {
        for (uint8_t value : sample) {
            if (value >= kBackTouchThreshold) {
                return true;
            }
        }
        return false;
    }

    int BackTouchPosition(const std::array<uint8_t, Si12tBackTouchPanel::kChannelCount>& sample) const {
        const int left = sample[0];
        const int center = sample[1];
        const int right = sample[2];
        const int total = left + center + right;
        if (total == 0) {
            return 0;
        }
        return (left * -100 + center * 0 + right * 100) / total;
    }

    void OnBackTouchGesture(BackTouchGesture gesture) {
        auto& app = Application::GetInstance();
        switch (gesture) {
            case BackTouchGesture::Pressed:
                app.NotifyLivenessTouchPressed("touch_back_pressed");
                break;
            case BackTouchGesture::Tap:
                app.NotifyLivenessTouchTap("touch_back_tap");
                break;
            case BackTouchGesture::ForwardSwipe:
                app.NotifyLivenessTouchTap("touch_back_forward_swipe");
                break;
            case BackTouchGesture::BackwardSwipe:
                app.NotifyLivenessTouchTap("touch_back_backward_swipe");
                break;
        }
        StartBackTouchFeedback(gesture);
    }

    void PollBackTouchPanel() {
        if (back_touch_panel_ == nullptr || !back_touch_panel_->IsAvailable()) {
            return;
        }

        std::array<uint8_t, Si12tBackTouchPanel::kChannelCount> sample = {};
        if (!back_touch_panel_->Sample(sample)) {
            return;
        }

        const bool touched = IsBackTouched(sample);
        if (touched && !back_touch_was_touched_) {
            back_touch_was_touched_ = true;
            back_touch_swiping_ = false;
            back_touch_start_position_ = BackTouchPosition(sample);
            back_touch_start_ms_ = esp_timer_get_time() / 1000;
            OnBackTouchGesture(BackTouchGesture::Pressed);
            return;
        }

        if (!touched && back_touch_was_touched_) {
            const int64_t duration_ms = (esp_timer_get_time() / 1000) - back_touch_start_ms_;
            const bool tap = !back_touch_swiping_ && duration_ms <= kBackTouchTapThresholdMs;
            back_touch_was_touched_ = false;
            back_touch_swiping_ = false;
            if (tap) {
                OnBackTouchGesture(BackTouchGesture::Tap);
            }
            return;
        }

        if (touched && back_touch_was_touched_ && !back_touch_swiping_) {
            const int delta = BackTouchPosition(sample) - back_touch_start_position_;
            if (delta >= kBackTouchSwipeThreshold) {
                back_touch_swiping_ = true;
                OnBackTouchGesture(BackTouchGesture::ForwardSwipe);
            } else if (delta <= -kBackTouchSwipeThreshold) {
                back_touch_swiping_ = true;
                OnBackTouchGesture(BackTouchGesture::BackwardSwipe);
            }
        }
    }

    void InitializeSi12tBackTouchPanel() {
        if (i2c_master_probe(i2c_bus_, Si12tBackTouchPanel::kAddress, pdMS_TO_TICKS(100)) != ESP_OK) {
            ESP_LOGI(TAG, "Si12T back touch not detected at 0x%02x", Si12tBackTouchPanel::kAddress);
            return;
        }

        back_touch_panel_ = new Si12tBackTouchPanel(i2c_bus_);
        if (!back_touch_panel_->IsAvailable()) {
            ESP_LOGW(TAG, "Si12T back touch probe succeeded but initialization failed");
            return;
        }

        esp_timer_create_args_t timer_args = {
            .callback = [](void* arg) {
                M5StackCoreS3Board* board = static_cast<M5StackCoreS3Board*>(arg);
                board->PollBackTouchPanel();
            },
            .arg = this,
            .dispatch_method = ESP_TIMER_TASK,
            .name = "back_touch_timer",
            .skip_unhandled_events = true,
        };
        ESP_ERROR_CHECK(esp_timer_create(&timer_args, &back_touch_timer_));
        ESP_ERROR_CHECK(esp_timer_start_periodic(back_touch_timer_, 50 * 1000));
    }

    void StartBackTouchFeedback(BackTouchGesture gesture) {
        if (gesture == BackTouchGesture::Pressed) {
            auto display = GetDisplay();
            Application::GetInstance().Schedule([display]() {
                display->SetEmotion("embarrassed");
            });
            return;
        }

        if (performance_running_) {
            return;
        }

        bool expected = false;
        if (!back_touch_feedback_running_.compare_exchange_strong(expected, true)) {
            return;
        }

        auto* args = new BackTouchFeedbackArgs{this, gesture};
        BaseType_t created = xTaskCreate(
            [](void* arg) {
                auto* args = static_cast<BackTouchFeedbackArgs*>(arg);
                auto* board = args->board;
                const BackTouchGesture gesture = args->gesture;
                delete args;
                board->RunBackTouchFeedback(gesture);
            },
            "back_touch_fx",
            4096,
            args,
            4,
            nullptr);
        if (created != pdPASS) {
            delete args;
            back_touch_feedback_running_.store(false);
            ESP_LOGW(TAG, "Failed to create back touch feedback task");
        }
    }

    void StartWakeWordHeadLift(const std::string& wake_word) {
        (void)wake_word;
        if (head_motion_ == nullptr || performance_running_ || back_touch_feedback_running_.load()) {
            return;
        }

        bool expected = false;
        if (!wake_word_head_lift_running_.compare_exchange_strong(expected, true)) {
            return;
        }

        BaseType_t created = xTaskCreate(
            [](void* arg) {
                auto* board = static_cast<M5StackCoreS3Board*>(arg);
                board->RunWakeWordHeadLift();
            },
            "wake_head_lift",
            4096,
            this,
            4,
            nullptr);
        if (created != pdPASS) {
            wake_word_head_lift_running_.store(false);
            ESP_LOGW(TAG, "Failed to create wake-word head lift task");
        }
    }

    void RunWakeWordHeadLift() {
        if (head_motion_ != nullptr) {
            const int pan = head_motion_->current_pan();
            ESP_LOGI(TAG, "StackChan wake-word head lift: pan=%d tilt=%d speed=%d",
                pan, kWakeWordHeadLiftTilt, kWakeWordHeadLiftSpeedMs);
            if (!head_motion_->LookAt(pan, kWakeWordHeadLiftTilt, kWakeWordHeadLiftSpeedMs)) {
                ESP_LOGW(TAG, "StackChan wake-word head lift skipped: %s", head_motion_->StatusText().c_str());
            }
        }

        wake_word_head_lift_running_.store(false);
        vTaskDelete(nullptr);
    }

    void RunBackTouchFeedback(BackTouchGesture gesture) {
        auto display = GetDisplay();
        auto& app = Application::GetInstance();
        const int center_pan = head_motion_->current_pan();
        const int center_tilt = head_motion_->current_tilt();

        switch (gesture) {
            case BackTouchGesture::Tap:
                display->SetEmotion("loving");
                app.PlaySound(Lang::Sounds::OGG_SUCCESS);
                head_motion_->Nod(1, 170, 9);
                display->SetEmotion("happy");
                vTaskDelay(pdMS_TO_TICKS(700));
                if (app.GetDeviceState() == kDeviceStateIdle) {
                    display->SetEmotion("neutral");
                }
                break;
            case BackTouchGesture::ForwardSwipe:
                RunBackTouchPetFeedback(center_pan, center_tilt, 14);
                break;
            case BackTouchGesture::BackwardSwipe:
                RunBackTouchPetFeedback(center_pan, center_tilt, -14);
                break;
            case BackTouchGesture::Pressed:
            default:
                break;
        }

        back_touch_feedback_running_.store(false);
        vTaskDelete(nullptr);
    }

    void RunBackTouchPetFeedback(int center_pan, int center_tilt, int pan_offset) {
        auto display = GetDisplay();
        auto& app = Application::GetInstance();
        const int pet_tilt = std::min(
            STACK_CHAN_SERVO_TILT_MAX_ANGLE,
            std::max(center_tilt + 36, 68));

        display->SetEmotion("embarrassed");
        head_motion_->LookAt(center_pan, pet_tilt, 210);
        vTaskDelay(pdMS_TO_TICKS(180));

        display->SetEmotion("loving");
        head_motion_->LookAt(center_pan + pan_offset, pet_tilt, 190);
        vTaskDelay(pdMS_TO_TICKS(140));
        head_motion_->LookAt(center_pan - pan_offset, pet_tilt, 190);
        vTaskDelay(pdMS_TO_TICKS(140));

        display->SetEmotion("happy");
        head_motion_->LookAt(center_pan, pet_tilt, 180);
        vTaskDelay(pdMS_TO_TICKS(260));
        head_motion_->LookAt(center_pan, center_tilt, 260);
        vTaskDelay(pdMS_TO_TICKS(300));
        if (app.GetDeviceState() == kDeviceStateIdle) {
            display->SetEmotion("neutral");
        }
    }

    void InitializeHeadMotion() {
        head_motion_ = new StackChanHeadMotion(i2c_bus_);
    }

    bool StartPerformance(const std::string& style) {
        if (performance_running_) {
            ESP_LOGI(TAG, "StackChan performance already running");
            return true;
        }
        if (!head_motion_->EnsureReady()) {
            return false;
        }

        performance_style_ = (style == "sing" || style == "dance") ? style : "sing_and_dance";
        performance_running_ = true;
        auto display = GetDisplay();
        display->SetEmotion(performance_style_ == "sing" ? "happy" : "laughing");
        display->SetStatus(performance_style_ == "sing" ? "小智在哼唱" : "小智在表演");

        BaseType_t created = xTaskCreate(
            [](void* arg) {
                auto* board = static_cast<M5StackCoreS3Board*>(arg);
                board->RunPerformanceDance();
            },
            "stackchan_perf",
            4096,
            this,
            5,
            nullptr);
        if (created != pdPASS) {
            performance_running_ = false;
            display->SetEmotion("neutral");
            display->SetStatus("待命");
            ESP_LOGW(TAG, "Failed to create StackChan performance task");
            return false;
        }
        return true;
    }

    void RunPerformanceDance() {
        struct Keyframe {
            int pan;
            int tilt;
            int speed_ms;
            int hold_ms;
            bool sound;
            const char* emotion;
        };

        static constexpr Keyframe kSing[] = {
            {0, 30, 220, 220, true, "happy"},
            {-18, 27, 260, 240, false, "happy"},
            {18, 27, 260, 240, false, "happy"},
            {-12, 24, 240, 220, true, "laughing"},
            {12, 24, 240, 220, false, "laughing"},
            {0, 34, 260, 260, false, "loving"},
            {-16, 30, 260, 220, true, "happy"},
            {16, 30, 260, 220, false, "happy"},
            {0, 28, 280, 300, false, "happy"},
        };
        static constexpr Keyframe kDance[] = {
            {0, 30, 180, 120, true, "laughing"},
            {-46, 24, 180, 180, false, "laughing"},
            {46, 24, 180, 180, true, "laughing"},
            {-52, 36, 150, 160, false, "cool"},
            {52, 36, 150, 160, true, "cool"},
            {0, 54, 150, 130, false, "surprised"},
            {0, 16, 150, 130, true, "surprised"},
            {-34, 22, 190, 180, false, "laughing"},
            {34, 42, 190, 180, true, "laughing"},
            {0, 30, 170, 120, false, "happy"},
            {-58, 28, 150, 150, true, "cool"},
            {58, 28, 150, 150, false, "cool"},
            {-24, 20, 170, 150, true, "laughing"},
            {24, 48, 170, 150, false, "laughing"},
            {0, 30, 240, 220, false, "happy"},
        };
        static constexpr Keyframe kSingAndDance[] = {
            {0, 30, 200, 140, true, "happy"},
            {-24, 26, 220, 180, false, "happy"},
            {24, 26, 220, 180, false, "laughing"},
            {-42, 23, 180, 170, true, "laughing"},
            {42, 23, 180, 170, false, "laughing"},
            {0, 50, 160, 130, true, "surprised"},
            {0, 18, 160, 130, false, "surprised"},
            {-54, 30, 150, 150, true, "cool"},
            {54, 30, 150, 150, false, "cool"},
            {-30, 24, 180, 160, true, "laughing"},
            {30, 42, 180, 160, false, "laughing"},
            {0, 28, 170, 120, false, "happy"},
            {-60, 28, 145, 140, true, "cool"},
            {60, 28, 145, 140, false, "cool"},
            {-18, 20, 170, 150, true, "laughing"},
            {18, 48, 170, 150, false, "laughing"},
            {-36, 26, 190, 170, true, "happy"},
            {36, 26, 190, 170, false, "happy"},
            {0, 30, 260, 260, false, "loving"},
        };

        auto& app = Application::GetInstance();
        auto display = GetDisplay();
        const Keyframe* sequence = kSingAndDance;
        size_t sequence_len = sizeof(kSingAndDance) / sizeof(kSingAndDance[0]);
        if (performance_style_ == "sing") {
            sequence = kSing;
            sequence_len = sizeof(kSing) / sizeof(kSing[0]);
        } else if (performance_style_ == "dance") {
            sequence = kDance;
            sequence_len = sizeof(kDance) / sizeof(kDance[0]);
        }

        app.PlaySound(performance_style_ == "dance" ? Lang::Sounds::OGG_POPUP : Lang::Sounds::OGG_SUCCESS);
        vTaskDelay(pdMS_TO_TICKS(70));

        for (size_t i = 0; i < sequence_len; ++i) {
            if (sequence[i].emotion != nullptr) {
                display->SetEmotion(sequence[i].emotion);
            }
            if (sequence[i].sound) {
                app.PlaySound((i % 2 == 0) ? Lang::Sounds::OGG_POPUP : Lang::Sounds::OGG_SUCCESS);
            }
            head_motion_->LookAt(sequence[i].pan, sequence[i].tilt, sequence[i].speed_ms);
            vTaskDelay(pdMS_TO_TICKS(sequence[i].hold_ms));
        }

        head_motion_->Nod(performance_style_ == "dance" ? 1 : 2, 180, 12);
        head_motion_->Home(300);
        display->SetEmotion("happy");
        display->SetStatus("待命");
        performance_running_ = false;
        vTaskDelay(pdMS_TO_TICKS(900));
        if (app.GetDeviceState() == kDeviceStateIdle) {
            display->SetEmotion("neutral");
        }
        vTaskDelete(nullptr);
    }

    void InitializeTools() {
        auto& mcp_server = McpServer::GetInstance();

        mcp_server.AddTool("self.motion.get_status",
            "Get Stack-chan head motion status and whether servo control is configured.",
            PropertyList(),
            [this](const PropertyList&) -> ReturnValue {
                return head_motion_->StatusText();
            });

        mcp_server.AddTool("self.motion.home",
            "Move Stack-chan head back to the neutral center pose.",
            PropertyList({
                Property("speed_ms", kPropertyTypeInteger, 250, 0, 2000),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->Home(properties["speed_ms"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.motion.look_at",
            "Move StackChan head to a pan/tilt pose. pan is -128 to 128 degrees; tilt is 5 to 85 degrees.",
            PropertyList({
                Property("pan", kPropertyTypeInteger, STACK_CHAN_SERVO_PAN_CENTER, STACK_CHAN_SERVO_PAN_MIN_ANGLE, STACK_CHAN_SERVO_PAN_MAX_ANGLE),
                Property("tilt", kPropertyTypeInteger, STACK_CHAN_SERVO_TILT_CENTER, STACK_CHAN_SERVO_TILT_MIN_ANGLE, STACK_CHAN_SERVO_TILT_MAX_ANGLE),
                Property("speed_ms", kPropertyTypeInteger, 300, 0, 2000),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->LookAt(
                        properties["pan"].value<int>(),
                        properties["tilt"].value<int>(),
                        properties["speed_ms"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.motion.search_person",
            "Turn toward a voice direction and hold for visual person acquisition.",
            PropertyList({
                Property("pan", kPropertyTypeInteger, STACK_CHAN_SERVO_PAN_CENTER, STACK_CHAN_SERVO_PAN_MIN_ANGLE, STACK_CHAN_SERVO_PAN_MAX_ANGLE),
                Property("tilt", kPropertyTypeInteger, STACK_CHAN_SERVO_TILT_CENTER, STACK_CHAN_SERVO_TILT_MIN_ANGLE, STACK_CHAN_SERVO_TILT_MAX_ANGLE),
                Property("span", kPropertyTypeInteger, 28, 8, 64),
                Property("speed_ms", kPropertyTypeInteger, 280, 120, 1000),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->SearchPerson(
                        properties["pan"].value<int>(),
                        properties["tilt"].value<int>(),
                        properties["span"].value<int>(),
                        properties["speed_ms"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.motion.nod",
            "Make Stack-chan nod naturally.",
            PropertyList({
                Property("times", kPropertyTypeInteger, 1, 1, 3),
                Property("speed_ms", kPropertyTypeInteger, 220, 100, 1000),
                Property("amplitude", kPropertyTypeInteger, 15, 5, 45),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->Nod(
                        properties["times"].value<int>(),
                        properties["speed_ms"].value<int>(),
                        properties["amplitude"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.motion.shake_head",
            "Make Stack-chan shake its head naturally.",
            PropertyList({
                Property("times", kPropertyTypeInteger, 1, 1, 3),
                Property("speed_ms", kPropertyTypeInteger, 220, 100, 1000),
                Property("amplitude", kPropertyTypeInteger, 15, 5, 45),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->ShakeHead(
                        properties["times"].value<int>(),
                        properties["speed_ms"].value<int>(),
                        properties["amplitude"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.motion.set_servo",
            "Set one Stack-chan head servo directly for calibration. axis must be pan or tilt.",
            PropertyList({
                Property("axis", kPropertyTypeString, "pan"),
                Property("angle", kPropertyTypeInteger, 0, STACK_CHAN_SERVO_PAN_MIN_ANGLE, STACK_CHAN_SERVO_PAN_MAX_ANGLE),
                Property("speed_ms", kPropertyTypeInteger, 250, 0, 2000),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!head_motion_->SetServo(
                        properties["axis"].value<std::string>(),
                        properties["angle"].value<int>(),
                        properties["speed_ms"].value<int>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

        mcp_server.AddTool("self.performance.sing_and_dance",
            "Play a local Stack-chan performance with synchronized sound cues, expressions, and head motion. style can be sing, dance, or sing_and_dance.",
            PropertyList({
                Property("style", kPropertyTypeString, "sing_and_dance"),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                if (!StartPerformance(properties["style"].value<std::string>())) {
                    return head_motion_->StatusText();
                }
                return true;
            });

#if CONFIG_RESPEAKER_REMOTE_MIC_BRIDGE
        mcp_server.AddTool("self.audio_remote_mic.get_status",
            "Get the ReSpeaker remote microphone binding and pairing status.",
            PropertyList(),
            [this](const PropertyList&) -> ReturnValue {
                auto* remote_mic = static_cast<RemoteMicAudioCodec*>(GetAudioCodec());
                return remote_mic->StatusText();
            });

        mcp_server.AddTool("self.audio_remote_mic.start_pairing",
            "Return the fixed ReSpeaker remote microphone pairing token derived from this M5 device ID. The returned pairing_token should be entered into the ReSpeaker configuration portal.",
            PropertyList({
                Property("ttl_seconds", kPropertyTypeInteger, 300, 30, 1800),
                Property("token", kPropertyTypeString, ""),
            }),
            [this](const PropertyList& properties) -> ReturnValue {
                auto* remote_mic = static_cast<RemoteMicAudioCodec*>(GetAudioCodec());
                return remote_mic->StartPairing(
                    properties["ttl_seconds"].value<int>(),
                    properties["token"].value<std::string>());
            });

        mcp_server.AddTool("self.audio_remote_mic.clear_binding",
            "Clear the current ReSpeaker remote microphone binding.",
            PropertyList(),
            [this](const PropertyList&) -> ReturnValue {
                auto* remote_mic = static_cast<RemoteMicAudioCodec*>(GetAudioCodec());
                remote_mic->ClearBinding();
                return true;
            });
#endif
    }

    void InitializeSpi() {
        spi_bus_config_t buscfg = {};
        buscfg.mosi_io_num = GPIO_NUM_37;
        buscfg.miso_io_num = GPIO_NUM_NC;
        buscfg.sclk_io_num = GPIO_NUM_36;
        buscfg.quadwp_io_num = GPIO_NUM_NC;
        buscfg.quadhd_io_num = GPIO_NUM_NC;
        buscfg.max_transfer_sz = DISPLAY_WIDTH * DISPLAY_HEIGHT * sizeof(uint16_t);
        ESP_ERROR_CHECK(spi_bus_initialize(SPI3_HOST, &buscfg, SPI_DMA_CH_AUTO));
    }

    void InitializeIli9342Display() {
        ESP_LOGI(TAG, "Init IlI9342");

        esp_lcd_panel_io_handle_t panel_io = nullptr;
        esp_lcd_panel_handle_t panel = nullptr;

        ESP_LOGD(TAG, "Install panel IO");
        esp_lcd_panel_io_spi_config_t io_config = {};
        io_config.cs_gpio_num = GPIO_NUM_3;
        io_config.dc_gpio_num = GPIO_NUM_35;
        io_config.spi_mode = 2;
        io_config.pclk_hz = 40 * 1000 * 1000;
        io_config.trans_queue_depth = 10;
        io_config.lcd_cmd_bits = 8;
        io_config.lcd_param_bits = 8;
        ESP_ERROR_CHECK(esp_lcd_new_panel_io_spi(SPI3_HOST, &io_config, &panel_io));

        ESP_LOGD(TAG, "Install LCD driver");
        esp_lcd_panel_dev_config_t panel_config = {};
        panel_config.reset_gpio_num = GPIO_NUM_NC;
        panel_config.rgb_ele_order = LCD_RGB_ELEMENT_ORDER_BGR;
        panel_config.bits_per_pixel = 16;
        ESP_ERROR_CHECK(esp_lcd_new_panel_ili9341(panel_io, &panel_config, &panel));
        
        esp_lcd_panel_reset(panel);
        aw9523_->ResetIli9342();

        esp_lcd_panel_init(panel);
        esp_lcd_panel_invert_color(panel, true);
        esp_lcd_panel_swap_xy(panel, DISPLAY_SWAP_XY);
        esp_lcd_panel_mirror(panel, DISPLAY_MIRROR_X, DISPLAY_MIRROR_Y);

        display_ = new StackChanAvatarDisplay(panel_io, panel,
                                    DISPLAY_WIDTH, DISPLAY_HEIGHT, DISPLAY_OFFSET_X, DISPLAY_OFFSET_Y, DISPLAY_MIRROR_X, DISPLAY_MIRROR_Y, DISPLAY_SWAP_XY);
    }

     void InitializeCamera() {
        static esp_cam_ctlr_dvp_pin_config_t dvp_pin_config = {
            .data_width = CAM_CTLR_DATA_WIDTH_8,
            .data_io = {
                [0] = CAMERA_PIN_D0,
                [1] = CAMERA_PIN_D1,
                [2] = CAMERA_PIN_D2,
                [3] = CAMERA_PIN_D3,
                [4] = CAMERA_PIN_D4,
                [5] = CAMERA_PIN_D5,
                [6] = CAMERA_PIN_D6,
                [7] = CAMERA_PIN_D7,
            },
            .vsync_io = CAMERA_PIN_VSYNC,
            .de_io = CAMERA_PIN_HREF,
            .pclk_io = CAMERA_PIN_PCLK,
            .xclk_io = CAMERA_PIN_XCLK,
        };

        esp_video_init_sccb_config_t sccb_config = {
            .init_sccb = false,
            .i2c_handle = i2c_bus_,
            .freq = 100000,
        };

        esp_video_init_dvp_config_t dvp_config = {
            .sccb_config = sccb_config,
            .reset_pin = CAMERA_PIN_RESET,
            .pwdn_pin = CAMERA_PIN_PWDN,
            .dvp_pin = dvp_pin_config,
            .xclk_freq = XCLK_FREQ_HZ,
        };

        esp_video_init_config_t video_config = {
            .dvp = &dvp_config,
        };

        camera_ = new EspVideo(video_config);
        camera_->SetHMirror(false);
    }

    void InitializeVisualAttentionTracker() {
        if (visual_attention_running_ || camera_ == nullptr) {
            return;
        }
        visual_attention_running_ = true;
        BaseType_t created = xTaskCreate(
            [](void* arg) {
                auto* board = static_cast<M5StackCoreS3Board*>(arg);
                board->RunVisualAttentionTracker();
            },
            "m5_visual_attn",
            8192,
            this,
            3,
            nullptr);
        if (created != pdPASS) {
            visual_attention_running_ = false;
            ESP_LOGW(TAG, "Failed to create M5 visual attention tracker task");
            return;
        }
        ESP_LOGI(TAG, "M5 visual attention tracker started");
    }

    void RunVisualAttentionTracker() {
        vTaskDelay(pdMS_TO_TICKS(kVisualAttentionInitialDelayMs));
        while (true) {
            vTaskDelay(pdMS_TO_TICKS(kVisualAttentionProbeIntervalMs));

            auto& app = Application::GetInstance();
            if (!app.IsDeviceShadowChannelAvailable()) {
                continue;
            }

            VisualAttentionSample sample;
            if (!camera_->CaptureVisualAttention(sample)) {
                ESP_LOGW(TAG, "M5 visual attention sample failed");
                continue;
            }
            PublishVisualAttention(sample);
            vTaskDelay(1);
        }
    }

    void PublishVisualAttention(const VisualAttentionSample& sample) {
        auto& app = Application::GetInstance();
        if (!app.IsDeviceShadowChannelAvailable()) {
            return;
        }

        cJSON* root = cJSON_CreateObject();
        cJSON_AddStringToObject(root, "type", "visual_attention");
        cJSON_AddStringToObject(root, "event", sample.has_target ? "face_track" : "target_lost");
        cJSON_AddStringToObject(root, "sensor", "camera");
        cJSON_AddStringToObject(root, "deviceState", DeviceStateMachine::GetStateName(app.GetDeviceState()));
        cJSON_AddNumberToObject(root, "timestamp", esp_timer_get_time() / 1000);

        cJSON* vision = cJSON_CreateObject();
        cJSON_AddStringToObject(vision, "target_type", sample.target_type != nullptr ? sample.target_type : "unknown");
        cJSON_AddNumberToObject(vision, "center_x", sample.center_x);
        cJSON_AddNumberToObject(vision, "center_y", sample.center_y);
        cJSON_AddNumberToObject(vision, "width_ratio", sample.width_ratio);
        cJSON_AddNumberToObject(vision, "height_ratio", sample.height_ratio);
        cJSON_AddNumberToObject(vision, "confidence", sample.confidence);
        cJSON_AddNumberToObject(vision, "pan", sample.pan);
        if (head_motion_ != nullptr) {
            const int head_pan = head_motion_->current_pan();
            const int head_tilt = head_motion_->current_tilt();
            cJSON_AddNumberToObject(vision, "head_pan", head_pan);
            cJSON_AddNumberToObject(vision, "head_tilt", head_tilt);
            cJSON_AddNumberToObject(vision, "absolute_pan",
                std::min(std::max(head_pan + static_cast<int>(std::lround(sample.pan)), STACK_CHAN_SERVO_PAN_MIN_ANGLE),
                    STACK_CHAN_SERVO_PAN_MAX_ANGLE));
        }
        cJSON_AddNumberToObject(vision, "face_count", sample.face_count);
        cJSON_AddStringToObject(vision, "reason", sample.reason != nullptr ? sample.reason : "unknown");
        cJSON_AddStringToObject(vision, "detector", sample.detector != nullptr ? sample.detector : "unknown");
        cJSON_AddItemToObject(root, "vision", vision);

        char* json = cJSON_PrintUnformatted(root);
        std::string payload = json != nullptr ? json : "{}";
        cJSON_free(json);
        cJSON_Delete(root);

        if (!app.SendDeviceShadowMessage(payload)) {
            ESP_LOGW(TAG, "Failed to publish M5 visual attention");
            return;
        }
        const int64_t now_ms = esp_timer_get_time() / 1000;
        if (!sample.has_target || now_ms - last_visual_attention_log_ms_ >= kVisualAttentionLogIntervalMs) {
            last_visual_attention_log_ms_ = now_ms;
            ESP_LOGI(TAG, "M5 visual attention: %s", payload.c_str());
        } else {
            ESP_LOGD(TAG, "M5 visual attention: %s", payload.c_str());
        }
    }

public:
    M5StackCoreS3Board() {
        InitializePowerSaveTimer();
        InitializeI2c();
        InitializeAxp2101();
        InitializeAw9523();
        I2cDetect();
        InitializeSpi();
        InitializeIli9342Display();
        InitializeCamera();
        InitializeFt6336TouchPad();
        InitializeHeadMotion();
        InitializeSi12tBackTouchPanel();
        InitializeTools();
        InitializeVisualAttentionTracker();
        GetBacklight()->RestoreBrightness();
    }

    virtual void OnWakeWordDetected(const std::string& wake_word) override {
        StartWakeWordHeadLift(wake_word);
    }

    virtual AudioCodec* GetAudioCodec() override {
        static CoreS3AudioCodec local_audio_codec(i2c_bus_,
            AUDIO_INPUT_SAMPLE_RATE,
            AUDIO_OUTPUT_SAMPLE_RATE,
            AUDIO_I2S_GPIO_MCLK,
            AUDIO_I2S_GPIO_BCLK,
            AUDIO_I2S_GPIO_WS,
            AUDIO_I2S_GPIO_DOUT,
            AUDIO_I2S_GPIO_DIN,
            AUDIO_CODEC_AW88298_ADDR,
            AUDIO_CODEC_ES7210_ADDR,
            AUDIO_INPUT_REFERENCE);
#if CONFIG_RESPEAKER_REMOTE_MIC_BRIDGE
        static RemoteMicAudioCodec remote_mic_codec(&local_audio_codec, 16000, 1);
        return &remote_mic_codec;
#else
        return &local_audio_codec;
#endif
    }

    virtual void RegisterDeviceShadowCapabilities(DeviceShadowCapabilityRegistry& registry) override {
        WifiBoard::RegisterDeviceShadowCapabilities(registry);
        registry.AddObjectSetting("motion.pose", "self.motion.look_at", {
            {"pan", DeviceShadowValueType::Integer, false, STACK_CHAN_SERVO_PAN_MIN_ANGLE, STACK_CHAN_SERVO_PAN_MAX_ANGLE},
            {"tilt", DeviceShadowValueType::Integer, false, STACK_CHAN_SERVO_TILT_MIN_ANGLE, STACK_CHAN_SERVO_TILT_MAX_ANGLE},
            {"speed_ms", DeviceShadowValueType::Integer, false, 0, 2000},
        }, [this]() {
            auto pose = cJSON_CreateObject();
            cJSON_AddNumberToObject(pose, "pan", head_motion_->current_pan());
            cJSON_AddNumberToObject(pose, "tilt", head_motion_->current_tilt());
            cJSON_AddNumberToObject(pose, "speed_ms", 0);
            return pose;
        });
    }

    virtual Display* GetDisplay() override {
        return display_;
    }

    virtual Camera* GetCamera() override {
        return camera_;
    }

    virtual bool GetBatteryLevel(int &level, bool& charging, bool& discharging) override {
        charging = pmic_->IsCharging();
        discharging = pmic_->IsDischarging();

        level = pmic_->GetBatteryLevel();
        return true;
    }

    virtual void SetPowerSaveLevel(PowerSaveLevel level) override {
        if (level != PowerSaveLevel::LOW_POWER) {
            power_save_timer_->WakeUp();
        }
        WifiBoard::SetPowerSaveLevel(level);
    }

    virtual Backlight *GetBacklight() override {
        static CustomBacklight backlight(pmic_);
        return &backlight;
    }
};

DECLARE_BOARD(M5StackCoreS3Board);
