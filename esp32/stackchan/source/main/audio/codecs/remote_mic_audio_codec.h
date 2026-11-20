#ifndef _REMOTE_MIC_AUDIO_CODEC_H
#define _REMOTE_MIC_AUDIO_CODEC_H

#include "audio_codec.h"

#include <atomic>
#include <cstdint>
#include <deque>
#include <functional>
#include <mutex>
#include <string>

#include <freertos/FreeRTOS.h>
#include <freertos/task.h>
#include <lwip/sockets.h>

class RemoteMicAudioCodec : public AudioCodec {
public:
    RemoteMicAudioCodec(AudioCodec* output_codec, int input_sample_rate, int input_channels);
    virtual ~RemoteMicAudioCodec();

    virtual void Start() override;
    virtual void SetOutputVolume(int volume) override;
    virtual void EnableInput(bool enable) override;
    virtual void EnableOutput(bool enable) override;
    virtual void OnVoiceDirection(std::function<void(float angle_degrees, float pan, float confidence, float energy)> callback) override;
    virtual VoiceDirectionMetrics GetLastVoiceDirectionMetrics() const override;
    virtual bool input_is_preprocessed() const override { return true; }

    std::string StatusText();
    std::string StartPairing(int ttl_seconds, const std::string& requested_token = "");
    void ClearBinding();

protected:
    virtual int Read(int16_t* dest, int samples) override;
    virtual int Write(const int16_t* data, int samples) override;

private:
    enum class InputRoute {
        kNone,
        kRemote,
        kLocal,
    };

    struct __attribute__((packed)) PacketHeader {
        char magic[4];
        uint8_t version;
        uint8_t codec;
        uint8_t channels;
        uint8_t flags;
        uint16_t sample_rate;
        uint16_t samples;
        uint32_t sequence;
        uint32_t timestamp_ms;
        uint32_t mic_id_hash;
        uint32_t target_id_hash;
        uint8_t auth_tag[16];
    };
    static_assert(sizeof(PacketHeader) == 44, "unexpected remote mic packet header size");

    static constexpr char kMagic[4] = {'R', 'S', 'M', '2'};
    static constexpr uint8_t kVersion = 2;
    static constexpr uint8_t kCodecPcm16 = 1;

    AudioCodec* output_codec_;
    TaskHandle_t listener_task_ = nullptr;
    TaskHandle_t control_task_ = nullptr;
    std::atomic<bool> listener_stop_{false};
    std::atomic<bool> control_stop_{false};
    std::atomic<int> sockfd_{-1};
    std::atomic<int> control_sockfd_{-1};

    mutable std::mutex buffer_mutex_;
    std::mutex binding_mutex_;
    std::deque<int16_t> input_buffer_;
    std::string local_device_id_;
    uint32_t local_device_hash_ = 0;
    std::string bound_mic_id_;
    std::string mic_secret_;
    std::string pairing_token_;
    int64_t pairing_token_expires_us_ = 0;
    uint32_t bound_mic_hash_ = 0;
    int64_t last_packet_us_ = 0;
    uint32_t last_sequence_ = 0;
    bool have_sequence_ = false;
    uint32_t packet_count_ = 0;
    uint32_t dropped_samples_ = 0;
    InputRoute last_input_route_ = InputRoute::kNone;
    int64_t last_input_route_log_us_ = 0;
    int64_t last_input_failure_log_us_ = 0;
    uint32_t remote_read_frames_ = 0;
    uint32_t local_read_frames_ = 0;
    uint32_t local_fallback_during_output_count_ = 0;
    uint32_t input_underflow_count_ = 0;
    bool remote_link_active_logged_ = false;
    int64_t last_remote_link_log_us_ = 0;
    std::atomic<int64_t> last_output_us_{0};
    std::atomic<uint32_t> output_write_count_{0};
    int64_t last_direction_us_ = 0;
    uint32_t last_direction_sequence_ = 0;
    bool have_direction_sequence_ = false;
    int last_direction_doa_ = -1;
    int last_direction_vad_ = 0;
    int last_direction_status_ = -1;
    float last_direction_pan_ = 0.0f;
    float last_direction_confidence_ = 0.0f;
    VoiceDirectionMetrics last_direction_metrics_;
    uint32_t direction_packet_count_ = 0;
    uint32_t direction_auth_fallback_count_ = 0;
    uint32_t direction_reject_count_ = 0;
    int64_t last_direction_reject_log_us_ = 0;
    uint32_t sequence_gap_count_ = 0;
    int64_t last_sequence_gap_log_us_ = 0;
    std::function<void(float angle_degrees, float pan, float confidence, float energy)> voice_direction_callback_;

    void LoadBinding();
    void SaveBinding(const std::string& mic_id, const std::string& secret);
    void EnsureNetworkStackReady();
    void StartListener();
    void StopListener();
    void ListenerLoop();
    void StartControlService();
    void StopControlService();
    void ControlLoop();
    void HandleControlMessage(int fd, const uint8_t* data, int len, const sockaddr_in& source_addr);
    void HandleDirectionMessage(cJSON* root);
    void HandlePacket(const uint8_t* data, int len);
    bool IsRemoteActiveLocked(int64_t now_us) const;
    bool IsOutputRecentlyActive(int64_t now_us) const;
    int OutputAgeMs(int64_t now_us) const;
    const char* InputRouteName(InputRoute route) const;
    void LogInputRoute(InputRoute route, int samples, size_t buffered_samples, const char* reason);
    void LogInputReadFailure(const char* reason, int requested_samples);
    bool IsPairingTokenValidLocked(const std::string& token, int64_t now_us) const;
    bool RecoverUnverifiedBinding(const std::string& mic_id, const std::string& bound_m5_id);
    bool IsPacketAuthorized(const PacketHeader& header, const uint8_t* data, int len);
    std::string GeneratePairingToken() const;
    std::string GenerateSecret() const;
    uint32_t HashId(const std::string& value) const;
    bool CalculateHmacTag(const std::string& secret, const uint8_t* data, int len, uint8_t out[16]) const;
    bool CalculateAuthTag(const std::string& secret, const uint8_t* data, int len, uint8_t out[16]) const;
    bool IsDirectionMessageAuthorized(const std::string& mic_id, const std::string& bound_m5_id, uint32_t sequence, int64_t timestamp_ms, int doa, int vad, int status, const std::string& auth_tag);
    float DirectionDoaToBearing(int doa) const;
    float BearingToPan(float bearing_degrees) const;
    float DirectionDoaToPan(int doa) const;
};

#endif // _REMOTE_MIC_AUDIO_CODEC_H
