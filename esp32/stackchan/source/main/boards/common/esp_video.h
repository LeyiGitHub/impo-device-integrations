#pragma once
#include "sdkconfig.h"

#include <lvgl.h>
#include <thread>
#include <memory>
#include <vector>
#include <mutex>

#include <freertos/FreeRTOS.h>
#include <freertos/queue.h>

#include "camera.h"
#include "jpg/image_to_jpeg.h"
#include "esp_video_init.h"

struct JpegChunk {
    uint8_t* data;
    size_t len;
};

struct VisualAttentionSample {
    bool has_target = false;
    float center_x = 0.5f;
    float center_y = 0.5f;
    float width_ratio = 0.0f;
    float height_ratio = 0.0f;
    float confidence = 0.0f;
    float pan = 0.0f;
    int face_count = 0;
    const char* reason = "no_target";
    const char* target_type = "no_target";
    const char* detector = "none";
};

class EspVideo : public Camera {
private:
    struct FrameBuffer {
        uint8_t *data = nullptr;
        size_t len = 0;
        uint16_t width = 0;
        uint16_t height = 0;
        v4l2_pix_fmt_t format = 0;
    } frame_;
    v4l2_pix_fmt_t sensor_format_ = 0;
#ifdef CONFIG_XIAOZHI_ENABLE_ROTATE_CAMERA_IMAGE
    uint16_t sensor_width_ = 0;
    uint16_t sensor_height_ = 0;
#endif  // CONFIG_XIAOZHI_ENABLE_ROTATE_CAMERA_IMAGE
    int video_fd_ = -1;
    bool streaming_on_ = false;
    struct MmapBuffer { void *start = nullptr; size_t length = 0; };
    std::vector<MmapBuffer> mmap_buffers_;
    std::string explain_url_;
    std::string explain_token_;
    std::thread encoder_thread_;
    std::recursive_mutex frame_mutex_;

    bool CaptureLocked(bool update_preview = true);
    bool AnalyzeVisualAttentionLocked(VisualAttentionSample& sample) const;

public:
    EspVideo(const esp_video_init_config_t& config);
    ~EspVideo();

    virtual void SetExplainUrl(const std::string& url, const std::string& token);
    virtual bool Capture();
    virtual bool Capture(bool update_preview) override;
    bool CaptureVisualAttention(VisualAttentionSample& sample);
    // 翻转控制函数
    virtual bool SetHMirror(bool enabled) override;
    virtual bool SetVFlip(bool enabled) override;
    virtual std::string Explain(const std::string& question) override;
    virtual std::string Explain(const std::string& question, int jpeg_quality) override;
};
