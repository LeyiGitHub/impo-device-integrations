#include "modem_tls_network.h"

#include <pthread.h>
#include <algorithm>
#include <array>
#include <cerrno>
#include <chrono>
#include <condition_variable>
#include <cstring>
#include <ctime>
#include <deque>
#include <mutex>
#include <new>
#include <utility>
#include <vector>

#include <esp_crt_bundle.h>
#include <esp_log.h>
#ifdef ESP_PLATFORM
#include <esp_pthread.h>
#include "sdkconfig.h"
#endif
#include <mbedtls/net_sockets.h>
#include <mbedtls/ssl.h>

#include "http_client.h"
#include "modem_clock.h"
#include "web_socket.h"

namespace xiaowei {
namespace {

constexpr char kTag[] = "ModemTls";
constexpr size_t kRxCapacity = 32 * 1024;
constexpr size_t kTxCapacity = 16 * 1024;
constexpr size_t kTxMessages = 64;
constexpr size_t kPlaintextChunk = 2048;
constexpr size_t kWorkerStack = 16 * 1024;
using Clock = std::chrono::steady_clock;
using namespace std::chrono_literals;

// Sessions never leave RAM or cross network decorators, hostnames or ports.
// Saving a TLS session does not preserve an application/WebSocket conversation.
struct SavedSession {
    mbedtls_ssl_session value;
    SavedSession() { mbedtls_ssl_session_init(&value); }
    ~SavedSession() { mbedtls_ssl_session_free(&value); }
};
class SessionCache {
    struct Entry {
        std::string host;
        int port;
        Clock::time_point saved;
        std::shared_ptr<SavedSession> session;
    };
    std::mutex mutex_;
    std::deque<Entry> entries_;

public:
    std::shared_ptr<SavedSession> Offer(mbedtls_ssl_context& ssl, const std::string& host,
                                        int port) {
#if CONFIG_ESP_TLS_CLIENT_SESSION_TICKETS
        std::lock_guard lock(mutex_);
        const auto now = Clock::now();
        for (auto it = entries_.begin(); it != entries_.end();) {
            if (now - it->saved >= 10min) {
                it = entries_.erase(it);
                continue;
            }
            if (it->host == host && it->port == port) {
                auto session = it->session;
                if (mbedtls_ssl_set_session(&ssl, &session->value) == 0)
                    return session;
                entries_.erase(it);
                return {};
            }
            ++it;
        }
#endif
        return {};
    }

    bool Save(mbedtls_ssl_context& ssl, const std::string& host, int port,
              const std::shared_ptr<SavedSession>& offered = {},
              std::shared_ptr<SavedSession>* latest = nullptr) {
#if CONFIG_ESP_TLS_CLIENT_SESSION_TICKETS
        auto fresh = std::make_shared<SavedSession>();
        if (mbedtls_ssl_get_session(&ssl, &fresh->value) != 0)
            return false;  // TLS 1.3 may not have received a ticket yet.
        bool id_resumed = false;
        if (offered && mbedtls_ssl_get_version_number(&ssl) == MBEDTLS_SSL_VERSION_TLS1_2) {
            const auto n = mbedtls_ssl_session_get_id_len(&offered->value);
            id_resumed = n && n == mbedtls_ssl_session_get_id_len(&fresh->value) &&
                         std::memcmp(*mbedtls_ssl_session_get_id(&offered->value),
                                     *mbedtls_ssl_session_get_id(&fresh->value), n) == 0;
        }
        std::lock_guard lock(mutex_);
        for (auto it = entries_.begin(); it != entries_.end();)
            if (it->host == host && it->port == port)
                it = entries_.erase(it);
            else
                ++it;
        if (entries_.size() >= 4)
            entries_.pop_front();
        if (latest)
            *latest = fresh;
        entries_.push_back({host, port, Clock::now(), std::move(fresh)});
        return id_resumed;
#else
        return false;
#endif
    }

    void Invalidate(const std::shared_ptr<SavedSession>& offered) {
        if (!offered)
            return;
        std::lock_guard lock(mutex_);
        for (auto it = entries_.begin(); it != entries_.end();)
            if (it->session == offered)
                it = entries_.erase(it);
            else
                ++it;
    }
};

// Raw callbacks own only a weak reference. Neither the AT receive task nor its
// URC lock can become dependent on TLS, an AT command, or an application callback.
struct TlsState {
    NetworkInterface* network;
    std::shared_ptr<SessionCache> sessions;
    int connect_id;
    std::mutex mutex;
    std::condition_variable cv;
    std::array<unsigned char, kRxCapacity> rx{};
    size_t rx_head = 0;
    size_t rx_size = 0;
    std::deque<std::string> tx;
    size_t tx_size = 0;
    size_t tx_messages = 0;
    uint64_t revision = 0;
    bool active = false;
    bool stopping = false;
    bool raw_closed = false;
    bool ready = false;
    bool handshake_done = false;
    bool notified = false;
    NetworkError error = NetworkError::NotInitialized();
    std::string host;
    int port = 0;
    std::function<void(const std::string&)> on_stream;
    std::function<void()> on_disconnected;
    std::atomic<bool>* owner_connected = nullptr;
    std::unique_ptr<Tcp> raw;
    Clock::time_point handshake_deadline;
    bool collect_handshake_metrics = false;
    Clock::duration handshake_send_time{};
    unsigned int handshake_send_calls = 0;

    TlsState(NetworkInterface& raw_network, int id, std::shared_ptr<SessionCache> cache)
        : network(&raw_network), sessions(std::move(cache)), connect_id(id) {}

    void SetConnected(bool value) {
        ready = value;
        if (owner_connected)
            owner_connected->store(value);
    }

    // Caller holds mutex. Preserve the first concrete failure.
    void Stop(NetworkError reason) {
        if (!stopping)
            error = reason;
        stopping = true;
        SetConnected(false);
        ++revision;
        cv.notify_all();
    }
};

// IDF's pthread_self() asserts on native FreeRTOS callers such as main_task.
// C++ task-local storage is valid on both native tasks and pthread workers.
thread_local const TlsState* current_tls_worker = nullptr;

void NotifyDisconnected(const std::shared_ptr<TlsState>& state) {
    std::function<void()> callback;
    {
        std::lock_guard lock(state->mutex);
        if (!state->active || state->notified)
            return;
        state->notified = true;
        callback = state->on_disconnected;
    }
    if (callback)
        callback();
}

int BioReceive(void* opaque, unsigned char* output, size_t length) {
    auto& state = *static_cast<TlsState*>(opaque);
    std::lock_guard lock(state.mutex);
    if (state.stopping)
        return MBEDTLS_ERR_NET_CONN_RESET;
    if (state.rx_size == 0)
        return state.raw_closed ? 0 : MBEDTLS_ERR_SSL_WANT_READ;
    auto count = std::min(length, state.rx_size);
    auto first = std::min(count, kRxCapacity - state.rx_head);
    std::memcpy(output, state.rx.data() + state.rx_head, first);
    std::memcpy(output + first, state.rx.data(), count - first);
    state.rx_head = (state.rx_head + count) % kRxCapacity;
    state.rx_size -= count;
    return static_cast<int>(count);
}

int BioSend(void* opaque, const unsigned char* data, size_t length) {
    auto& state = *static_cast<TlsState*>(opaque);
    {
        std::lock_guard lock(state.mutex);
        if (state.stopping)
            return MBEDTLS_ERR_NET_CONN_RESET;
    }
    // Only the TLS worker calls this, with no queue lock held. MIP acknowledgments
    // can themselves require the AT receive callback to append to the RX ring.
    const auto started = state.collect_handshake_metrics ? Clock::now() : Clock::time_point{};
    auto result = state.raw->Send(std::string(reinterpret_cast<const char*>(data), length));
    if (state.collect_handshake_metrics) {
        state.handshake_send_time += Clock::now() - started;
        ++state.handshake_send_calls;
    }
    if (result <= 0 || static_cast<size_t>(result) > length)
        return MBEDTLS_ERR_NET_SEND_FAILED;
    return result;
}

bool Stopping(const std::shared_ptr<TlsState>& state) {
    std::lock_guard lock(state->mutex);
    return state->stopping;
}

void Stop(const std::shared_ptr<TlsState>& state, NetworkError error) {
    std::lock_guard lock(state->mutex);
    state->Stop(error);
}

void WaitForWork(const std::shared_ptr<TlsState>& state, uint64_t revision) {
    std::unique_lock lock(state->mutex);
    state->cv.wait_for(lock, 20ms, [&] { return state->stopping || state->revision != revision; });
}

void RunTls(const std::shared_ptr<TlsState>& state) {
    mbedtls_ssl_context ssl;
    mbedtls_ssl_config config;
    mbedtls_ssl_init(&ssl);
    mbedtls_ssl_config_init(&config);

    std::shared_ptr<SavedSession> offered, cached;
    auto run = [&] {
        auto result =
            mbedtls_ssl_config_defaults(&config, MBEDTLS_SSL_IS_CLIENT,
                                        MBEDTLS_SSL_TRANSPORT_STREAM, MBEDTLS_SSL_PRESET_DEFAULT);
        if (result != 0) {
            Stop(state, NetworkError::TlsFailed(result));
            return;
        }
        mbedtls_ssl_conf_authmode(&config, MBEDTLS_SSL_VERIFY_REQUIRED);
        mbedtls_ssl_conf_min_tls_version(&config, MBEDTLS_SSL_VERSION_TLS1_2);
        auto bundle_result = esp_crt_bundle_attach(&config);
        if (bundle_result != ESP_OK) {
            Stop(state, NetworkError::TlsFailed(bundle_result));
            return;
        }
        result = mbedtls_ssl_setup(&ssl, &config);
        if (result == 0)
            result = mbedtls_ssl_set_hostname(&ssl, state->host.c_str());
        if (result != 0) {
            Stop(state, NetworkError::TlsFailed(result));
            return;
        }

        offered = state->sessions->Offer(ssl, state->host, state->port);
        cached = offered;

        state->raw = state->network->CreateTcp(state->connect_id);
        if (!state->raw) {
            Stop(state, NetworkError::NotInitialized());
            return;
        }
        std::weak_ptr<TlsState> weak = state;
        state->raw->OnStream([weak](const std::string& data) {
            auto shared = weak.lock();
            if (!shared)
                return;
            std::lock_guard lock(shared->mutex);
            if (shared->stopping)
                return;
            if (data.size() > kRxCapacity - shared->rx_size) {
                shared->Stop(NetworkError::ReceiveFailed(ENOBUFS));
                return;
            }
            auto tail = (shared->rx_head + shared->rx_size) % kRxCapacity;
            auto first = std::min(data.size(), kRxCapacity - tail);
            std::memcpy(shared->rx.data() + tail, data.data(), first);
            std::memcpy(shared->rx.data(), data.data() + first, data.size() - first);
            shared->rx_size += data.size();
            ++shared->revision;
            shared->cv.notify_all();
        });
        state->raw->OnDisconnected([weak] {
            auto shared = weak.lock();
            if (!shared)
                return;
            std::lock_guard lock(shared->mutex);
            shared->raw_closed = true;
            ++shared->revision;
            shared->cv.notify_all();
        });
        mbedtls_ssl_set_bio(&ssl, state.get(), BioSend, BioReceive, nullptr);
        if (Stopping(state))
            return;
        const auto tcp_started = Clock::now();
        auto connected = state->raw->Connect(state->host, state->port);
        const auto handshake_started = Clock::now();
        if (!connected) {
            Stop(state, connected.error());
            return;
        }

        Clock::duration handshake_wait_time{};
        while (!Stopping(state)) {
            uint64_t revision;
            {
                std::lock_guard lock(state->mutex);
                revision = state->revision;
            }
            if (Clock::now() >= state->handshake_deadline) {
                Stop(state, NetworkError::Timeout());
                return;
            }
            result = mbedtls_ssl_handshake(&ssl);
            if (result == 0)
                break;
            if (result != MBEDTLS_ERR_SSL_WANT_READ && result != MBEDTLS_ERR_SSL_WANT_WRITE) {
                Stop(state, NetworkError::TlsFailed(result));
                return;
            }
            const auto wait_started = Clock::now();
            WaitForWork(state, revision);
            handshake_wait_time += Clock::now() - wait_started;
        }
        if (Stopping(state))
            return;
        if (mbedtls_ssl_get_verify_result(&ssl) != 0) {
            Stop(state, NetworkError::TlsFailed());
            return;
        }
        const bool session_id_resumed =
            state->sessions->Save(ssl, state->host, state->port, offered, &cached);
        state->collect_handshake_metrics = false;
        const auto elapsed_ms = [](Clock::duration elapsed) {
            return static_cast<unsigned long long>(
                std::chrono::duration_cast<std::chrono::milliseconds>(elapsed).count());
        };
        ESP_LOGI(kTag,
                 "TLS ready: tcp_ms=%llu handshake_ms=%llu wait_ms=%llu bio_send_ms=%llu "
                 "bio_calls=%u id=%d resume_offered=%d session_id_resumed=%d",
                 elapsed_ms(handshake_started - tcp_started),
                 elapsed_ms(Clock::now() - handshake_started), elapsed_ms(handshake_wait_time),
                 elapsed_ms(state->handshake_send_time), state->handshake_send_calls,
                 state->connect_id, bool(offered), session_id_resumed);
        {
            std::lock_guard lock(state->mutex);
            if (state->stopping)
                return;
            state->SetConnected(true);
            state->handshake_done = true;
            state->cv.notify_all();
        }

        std::array<unsigned char, kPlaintextChunk> plaintext;
        std::string current;
        size_t offset = 0;
        std::string pending_read;
        Clock::time_point send_deadline;
        while (!Stopping(state)) {
            bool progress = false;
            uint64_t revision;
            {
                std::lock_guard lock(state->mutex);
                revision = state->revision;
                if (current.empty() && !state->tx.empty()) {
                    current = std::move(state->tx.front());
                    state->tx.pop_front();
                    offset = 0;
                    send_deadline = Clock::now() + 10s;
                }
            }
            if (!current.empty()) {
                if (Clock::now() >= send_deadline) {
                    Stop(state, NetworkError::Timeout());
                    break;
                }
                auto count = std::min(kPlaintextChunk, current.size() - offset);
                result = mbedtls_ssl_write(
                    &ssl, reinterpret_cast<const unsigned char*>(current.data() + offset), count);
                if (result > 0) {
                    offset += result;
                    progress = true;
                    if (offset == current.size()) {
                        std::lock_guard lock(state->mutex);
                        state->tx_size -= current.size();
                        --state->tx_messages;
                        current.clear();
                    }
                } else if (result == MBEDTLS_ERR_SSL_RECEIVED_NEW_SESSION_TICKET) {
                    state->sessions->Save(ssl, state->host, state->port, {}, &cached);
                    progress = true;
                } else if (result != MBEDTLS_ERR_SSL_WANT_READ &&
                           result != MBEDTLS_ERR_SSL_WANT_WRITE) {
                    Stop(state, NetworkError::TransmitFailed(result));
                    break;
                }
            }
            if (Stopping(state))
                break;
            if (pending_read.empty()) {
                result = mbedtls_ssl_read(&ssl, plaintext.data(), plaintext.size());
                if (result > 0) {
                    pending_read.assign(reinterpret_cast<const char*>(plaintext.data()), result);
                    progress = true;
                } else if (result == MBEDTLS_ERR_SSL_RECEIVED_NEW_SESSION_TICKET) {
                    // mbedTLS 4 reports TLS 1.3 post-handshake tickets as a
                    // control result. They are neither plaintext nor EOF.
                    state->sessions->Save(ssl, state->host, state->port, {}, &cached);
                    progress = true;
                } else if (result == 0 || result == MBEDTLS_ERR_SSL_PEER_CLOSE_NOTIFY) {
                    Stop(state, NetworkError::ServerDisconnected());
                    break;
                } else if (result != MBEDTLS_ERR_SSL_WANT_READ &&
                           result != MBEDTLS_ERR_SSL_WANT_WRITE) {
                    Stop(state, NetworkError::ReceiveFailed(result));
                    break;
                }
            }
            if (!pending_read.empty()) {
                std::function<void(const std::string&)> callback;
                {
                    std::lock_guard lock(state->mutex);
                    if (!state->stopping)
                        callback = state->on_stream;
                }
                // WebSocket registers its callbacks after Connect returns. Keep
                // one bounded plaintext chunk until that registration is ready.
                if (callback) {
                    callback(pending_read);
                    pending_read.clear();
                    progress = true;
                }
            }
            if (!progress)
                WaitForWork(state, revision);
        }
    };
    run();
    if (cached && Stopping(state)) {
        std::lock_guard lock(state->mutex);
        if (state->error.code != NetworkErrc::ServerDisconnected)
            state->sessions->Invalidate(cached);
    }
    {
        std::lock_guard lock(state->mutex);
        if (state->stopping && state->error.code != NetworkErrc::ServerDisconnected)
            ESP_LOGW(kTag, "TLS worker failed: code=%d native=%d",
                     static_cast<int>(state->error.code), state->error.native);
        state->SetConnected(false);
        state->handshake_done = true;
        state->cv.notify_all();
    }
    // A body consumer may be blocked waiting for HttpClient::Close. Wake that
    // consumer before waiting for raw callbacks or releasing TLS resources.
    NotifyDisconnected(state);
    if (state->raw) {
        state->raw->Disconnect();
        state->raw.reset();
    }
    mbedtls_ssl_free(&ssl);
    mbedtls_ssl_config_free(&config);
    // esp_crt_bundle_detach would release the process-global trust bundle.
    {
        std::lock_guard lock(state->mutex);
        state->tx.clear();
        state->tx_size = state->tx_messages = 0;
        state->rx_size = 0;
        state->active = false;
        state->cv.notify_all();
    }
}

class VerifiedTlsTcp final : public Tcp {
public:
    VerifiedTlsTcp(NetworkInterface& network, int id, std::shared_ptr<SessionCache> cache)
        : state_(std::make_shared<TlsState>(network, id, std::move(cache))) {
        state_->owner_connected = &connected_;
    }

    ~VerifiedTlsTcp() override {
        Disconnect();
        {
            std::lock_guard lock(state_->mutex);
            state_->owner_connected = nullptr;
            state_->on_stream = nullptr;
            state_->on_disconnected = nullptr;
        }
        // Self-destruction from an upper callback cannot join itself. The worker
        // owns State independently and will finish without touching this Tcp.
        std::lock_guard lock(join_mutex_);
        if (joinable_ && current_tls_worker == state_.get()) {
            pthread_detach(worker_);
            joinable_ = false;
        }
    }

    NetworkResult<> Connect(const std::string& host, int port) override {
        {
            std::lock_guard lock(join_mutex_);
            if (joinable_ && current_tls_worker == state_.get())
                return std::unexpected(NetworkError::InvalidArgument(EDEADLK));
        }
        Disconnect();
        if (host.empty() || host.size() > 253 || host.find('\0') != std::string::npos ||
            port <= 0 || port > 65535)
            return std::unexpected(NetworkError::InvalidArgument());
        // Certificate validity checks need an independently bootstrapped clock.
        auto now = std::time(nullptr);
        if (!IsValidClockTime(now)) {
            ESP_LOGW(kTag, "TLS refused: system clock invalid");
            return std::unexpected(NetworkError::TlsFailed(EINVAL));
        }
        {
            std::lock_guard lock(state_->mutex);
            state_->host = host;
            state_->port = port;
            state_->stopping = state_->raw_closed = state_->ready = state_->handshake_done =
                state_->notified = false;
            state_->active = true;
            state_->error = NetworkError::NotInitialized();
            state_->rx_head = state_->rx_size = 0;
            state_->handshake_deadline = Clock::now() + 15s;
            state_->collect_handshake_metrics = true;
            state_->handshake_send_time = {};
            state_->handshake_send_calls = 0;
        }
        pthread_attr_t attributes;
        auto error = pthread_attr_init(&attributes);
        if (error == 0) {
            error = pthread_attr_setstacksize(
                &attributes, std::max(kWorkerStack, static_cast<size_t>(PTHREAD_STACK_MIN)));
            if (error == 0) {
                // pthread attributes specify this worker's stack without changing
                // the caller's process/task-wide esp_pthread configuration.
                auto* argument = new (std::nothrow) std::shared_ptr<TlsState>(state_);
                if (!argument)
                    error = ENOMEM;
                else {
                    std::lock_guard lock(join_mutex_);
                    error = pthread_create(
                        &worker_, &attributes,
                        [](void* opaque) -> void* {
                            std::unique_ptr<std::shared_ptr<TlsState>> owner(
                                static_cast<std::shared_ptr<TlsState>*>(opaque));
                            current_tls_worker = owner->get();
                            RunTls(*owner);
                            current_tls_worker = nullptr;
                            return nullptr;
                        },
                        argument);
                    if (error == 0)
                        joinable_ = true;
                    else
                        delete argument;
                }
            }
            pthread_attr_destroy(&attributes);
        }
        if (error != 0) {
            std::lock_guard lock(state_->mutex);
            state_->active = false;
            state_->Stop(NetworkError::NotInitialized(error));
            return std::unexpected(state_->error);
        }
        std::unique_lock lock(state_->mutex);
        state_->cv.wait(lock, [&] { return state_->handshake_done || state_->stopping; });
        if (state_->ready)
            return {};
        auto failure = state_->error;
        last_error_ = failure;
        lock.unlock();
        Disconnect();
        ESP_LOGW(kTag, "TLS connection failed: code=%d native=%d", static_cast<int>(failure.code),
                 failure.native);
        return std::unexpected(failure);
    }

    void Disconnect() override {
        {
            std::lock_guard lock(state_->mutex);
            state_->Stop(NetworkError::ServerDisconnected());
        }
        // Do not hold the join lock while waking upper-layer body readers.
        NotifyDisconnected(state_);
        std::unique_lock lock(join_mutex_);
        if (joinable_ && current_tls_worker == state_.get())
            return;
        join_cv_.wait(lock, [&] { return !joining_; });
        if (!joinable_)
            return;
        joining_ = true;
        auto worker = worker_;
        lock.unlock();
        pthread_join(worker, nullptr);
        lock.lock();
        joinable_ = false;
        joining_ = false;
        join_cv_.notify_all();
    }

    int Send(const std::string& data) override {
        std::lock_guard lock(state_->mutex);
        if (!state_->ready || state_->stopping)
            return -1;
        if (data.empty())
            return 0;
        if (data.size() > kTxCapacity - state_->tx_size || state_->tx_messages >= kTxMessages) {
            state_->Stop(NetworkError::TransmitFailed(ENOBUFS));
            return -1;
        }
        state_->tx.push_back(data);
        state_->tx_size += data.size();
        ++state_->tx_messages;
        ++state_->revision;
        state_->cv.notify_all();
        return static_cast<int>(data.size());
    }

    void OnStream(std::function<void(const std::string&)> callback) override {
        std::lock_guard lock(state_->mutex);
        state_->on_stream = std::move(callback);
        ++state_->revision;
        state_->cv.notify_all();
    }

    void OnDisconnected(std::function<void()> callback) override {
        std::lock_guard lock(state_->mutex);
        state_->on_disconnected = std::move(callback);
    }

private:
    std::shared_ptr<TlsState> state_;
    std::mutex join_mutex_;
    std::condition_variable join_cv_;
    pthread_t worker_{};
    bool joinable_ = false;
    bool joining_ = false;
};

class VerifiedModemNetwork final : public NetworkInterface {
public:
    explicit VerifiedModemNetwork(NetworkInterface& raw) : raw_(raw) {}
    std::unique_ptr<Http> CreateHttp(int id) override {
        return std::make_unique<HttpClient>(this, id);
    }
    std::unique_ptr<Tcp> CreateTcp(int id) override { return raw_.CreateTcp(id); }
    std::unique_ptr<Tcp> CreateSsl(int id) override {
        return std::make_unique<VerifiedTlsTcp>(raw_, id, sessions_);
    }
    std::unique_ptr<Udp> CreateUdp(int id) override { return raw_.CreateUdp(id); }
    std::unique_ptr<Mqtt> CreateMqtt(int id) override { return raw_.CreateMqtt(id); }
    std::unique_ptr<WebSocket> CreateWebSocket(int id) override {
        return std::make_unique<WebSocket>(this, id);
    }

private:
    NetworkInterface& raw_;
    std::shared_ptr<SessionCache> sessions_ = std::make_shared<SessionCache>();
};

}  // namespace

std::unique_ptr<NetworkInterface> MakeVerifiedModemNetwork(NetworkInterface& raw) {
    return std::make_unique<VerifiedModemNetwork>(raw);
}

}  // namespace xiaowei
