/*
 * MCP Server Implementation
 * Reference: https://modelcontextprotocol.io/specification/2024-11-05
 */

#include "mcp_server.h"
#include <esp_log.h>
#include <esp_app_desc.h>
#include <algorithm>
#include <atomic>
#include <cstring>
#include <esp_pthread.h>
#include <new>
#include <memory>

#include "application.h"
#include "device_display.h"
#include "display.h"
#include "oled_display.h"
#include "board.h"
#include "settings.h"
#include "lvgl_theme.h"
#include "lvgl_display.h"

#define TAG "MCP"

namespace {
constexpr int kInteractiveCameraJpegQuality = 80;
constexpr int kBackgroundCameraJpegQuality = 50;
constexpr BaseType_t kInteractiveCameraTaskPriority = 1;
constexpr BaseType_t kBackgroundCameraTaskPriority = 4;
constexpr UBaseType_t kBackgroundToolTaskStackWords = 8192;
constexpr BaseType_t kBackgroundToolTaskPriority = 5;
constexpr BaseType_t kBackgroundToolTaskCore = 1;
std::atomic<bool> background_camera_tool_in_flight{false};

struct BackgroundToolCallContext {
    McpServer* server;
    int id;
    McpTool* tool;
    std::string tool_name;
    PropertyList arguments;
};

bool IsInlineToolCall(const std::string& tool_name) {
    return tool_name.rfind("self.audio_remote_mic.", 0) == 0;
}

bool IsBackgroundCameraToolCall(const std::string& tool_name, const PropertyList& arguments) {
    if (tool_name != "self.camera.take_photo") {
        return false;
    }
    const auto purpose = arguments["purpose"].value<std::string>();
    return arguments["silent"].value<bool>() ||
        arguments["background"].value<bool>() ||
        !arguments["display"].value<bool>() ||
        !arguments["show_preview"].value<bool>() ||
        !arguments["preview"].value<bool>() ||
        purpose == "background_visual_context" ||
        purpose == "model_visual_analysis";
}

class ScopedBackgroundAudioLoadReduction {
public:
    explicit ScopedBackgroundAudioLoadReduction(bool enabled) : enabled_(enabled) {
        if (!enabled_) {
            return;
        }
        auto& audio_service = Application::GetInstance().GetAudioService();
        was_wake_word_running_ = audio_service.IsWakeWordRunning();
        was_voice_processing_running_ = audio_service.IsAudioProcessorRunning();
        ESP_LOGI(TAG, "background camera reducing audio load: wake=%d voice=%d",
                 was_wake_word_running_ ? 1 : 0,
                 was_voice_processing_running_ ? 1 : 0);
        if (was_wake_word_running_) {
            audio_service.EnableWakeWordDetection(false);
        }
        if (was_voice_processing_running_) {
            audio_service.EnableVoiceProcessing(false);
        }
        vTaskDelay(pdMS_TO_TICKS(80));
    }

    ~ScopedBackgroundAudioLoadReduction() {
        if (!enabled_) {
            return;
        }
        auto& audio_service = Application::GetInstance().GetAudioService();
        if (was_voice_processing_running_) {
            audio_service.EnableVoiceProcessing(true);
        }
        if (was_wake_word_running_) {
            audio_service.EnableWakeWordDetection(true);
        }
        ESP_LOGI(TAG, "background camera restored audio load: wake=%d voice=%d",
                 was_wake_word_running_ ? 1 : 0,
                 was_voice_processing_running_ ? 1 : 0);
    }

private:
    bool enabled_ = false;
    bool was_wake_word_running_ = false;
    bool was_voice_processing_running_ = false;
};
}

McpServer::McpServer() {
}

McpServer::~McpServer() {
    for (auto tool : tools_) {
        delete tool;
    }
    tools_.clear();
}

void McpServer::AddCommonTools() {
    // *Important* To speed up the response time, we add the common tools to the beginning of
    // the tools list to utilize the prompt cache.
    // **重要** 为了提升响应速度，我们把常用的工具放在前面，利用 prompt cache 的特性。

    // Backup the original tools list and restore it after adding the common tools.
    auto original_tools = std::move(tools_);
    auto& board = Board::GetInstance();

    // Do not add custom tools here.
    // Custom tools must be added in the board's InitializeTools function.

    AddTool("self.get_device_status",
        "Provides the real-time information of the device, including the current status of the audio speaker, screen, battery, network, etc.\n"
        "Use this tool for: \n"
        "1. Answering questions about current condition (e.g. what is the current volume of the audio speaker?)\n"
        "2. As the first step to control the device (e.g. turn up / down the volume of the audio speaker, etc.)",
        PropertyList(),
        [&board](const PropertyList& properties) -> ReturnValue {
            return board.GetDeviceStatusJson();
        });

    AddTool("self.audio_speaker.set_volume", 
        "Set the volume of the audio speaker. If the current volume is unknown, you must call `self.get_device_status` tool first and then call this tool.",
        PropertyList({
            Property("volume", kPropertyTypeInteger, 0, 100)
        }), 
        [&board](const PropertyList& properties) -> ReturnValue {
            auto codec = board.GetAudioCodec();
            codec->SetOutputVolume(properties["volume"].value<int>());
            Application::GetInstance().NotifyDeviceShadowSettingsChanged("mcp_settings_changed");
            return true;
        });
    
    auto backlight = board.GetBacklight();
    if (backlight) {
        AddTool("self.screen.set_brightness",
            "Set the brightness of the screen.",
            PropertyList({
                Property("brightness", kPropertyTypeInteger, 0, 100)
            }),
            [backlight](const PropertyList& properties) -> ReturnValue {
                uint8_t brightness = static_cast<uint8_t>(properties["brightness"].value<int>());
                backlight->SetBrightness(brightness, true);
                Application::GetInstance().NotifyDeviceShadowSettingsChanged("mcp_settings_changed");
                return true;
            });
    }

#ifdef HAVE_LVGL
    auto display = board.GetDisplay();
    if (display && display->GetTheme() != nullptr) {
        AddTool("self.screen.set_theme",
            "Set the theme of the screen. The theme can be `light` or `dark`.",
            PropertyList({
                Property("theme", kPropertyTypeString)
            }),
            [display](const PropertyList& properties) -> ReturnValue {
                auto theme_name = properties["theme"].value<std::string>();
                auto& theme_manager = LvglThemeManager::GetInstance();
                auto theme = theme_manager.GetTheme(theme_name);
                if (theme != nullptr) {
                    display->SetTheme(theme);
                    Application::GetInstance().NotifyDeviceShadowSettingsChanged("mcp_settings_changed");
                    return true;
                }
                return false;
            });
    }

    auto camera = board.GetCamera();
    if (camera) {
        AddTool("self.camera.take_photo",
            "Always remember you have a camera. If the user asks you to see something, use this tool to take a photo and then explain it.\n"
            "Args:\n"
            "  `question`: The question that you want to ask about the photo.\n"
            "  `silent`: Optional. Set true for background visual analysis without showing the photo on screen.\n"
            "  `background`: Optional. Set true for background visual analysis without showing the photo on screen.\n"
            "  `display`: Optional. Set false to avoid showing the captured photo on screen.\n"
            "  `show_preview`: Optional. Set false to avoid showing the captured photo on screen.\n"
            "  `preview`: Optional. Set false to avoid showing the captured photo on screen.\n"
            "Return:\n"
            "  A JSON object that provides the photo information.",
            PropertyList({
                Property("question", kPropertyTypeString),
                Property("purpose", kPropertyTypeString, std::string("")),
                Property("silent", kPropertyTypeBoolean, false),
                Property("background", kPropertyTypeBoolean, false),
                Property("display", kPropertyTypeBoolean, true),
                Property("show_preview", kPropertyTypeBoolean, true),
                Property("preview", kPropertyTypeBoolean, true)
            }),
            [camera](const PropertyList& properties) -> ReturnValue {
                const auto purpose = properties["purpose"].value<std::string>();
                const bool hidden_preview =
                    properties["silent"].value<bool>() ||
                    properties["background"].value<bool>() ||
                    !properties["display"].value<bool>() ||
                    !properties["show_preview"].value<bool>() ||
                    !properties["preview"].value<bool>() ||
                    purpose == "background_visual_context" ||
                    purpose == "model_visual_analysis";
                const int jpeg_quality = hidden_preview
                    ? kBackgroundCameraJpegQuality
                    : kInteractiveCameraJpegQuality;
                ScopedBackgroundAudioLoadReduction audio_load_reduction(hidden_preview);
                TaskPriorityReset priority_reset(hidden_preview
                    ? kBackgroundCameraTaskPriority
                    : kInteractiveCameraTaskPriority);

                ESP_LOGI(TAG, "camera capture: preview=%d quality=%d purpose=%s",
                         hidden_preview ? 0 : 1,
                         jpeg_quality,
                         purpose.c_str());

                if (!camera->Capture(!hidden_preview)) {
                    throw std::runtime_error("Failed to capture photo");
                }
                auto question = properties["question"].value<std::string>();
                return camera->Explain(question, jpeg_quality);
            });
    }
#endif

    // Restore the original tools list to the end of the tools list
    tools_.insert(tools_.end(), original_tools.begin(), original_tools.end());
}

void McpServer::AddUserOnlyTools() {
    // System tools
    AddUserOnlyTool("self.get_system_info",
        "Get the system information",
        PropertyList(),
        [this](const PropertyList& properties) -> ReturnValue {
            auto& board = Board::GetInstance();
            return board.GetSystemInfoJson();
        });

    AddUserOnlyTool("self.reboot", "Reboot the system",
        PropertyList(),
        [this](const PropertyList& properties) -> ReturnValue {
            auto& app = Application::GetInstance();
            app.Schedule([&app]() {
                ESP_LOGW(TAG, "User requested reboot");
                vTaskDelay(pdMS_TO_TICKS(1000));

                app.Reboot();
            });
            return true;
        });

    AddTool("self.wake_word.get",
        "Get the current runtime custom AI-Assistant's name (wake word) configuration.",
        PropertyList(),
        [](const PropertyList& properties) -> ReturnValue {
            auto& app = Application::GetInstance();
            return app.GetAudioService().GetWakeWordConfigJson();
        });

    AddTool("self.wake_word.set",
        "Set the runtime custom AI-Assistant's name (wake word) without rebooting. The command must be ESP MultiNet pinyin, for example `xiao tu dou`.",
        PropertyList({
            Property("text", kPropertyTypeString),
            Property("command", kPropertyTypeString),
            Property("threshold", kPropertyTypeInteger, 20, 1, 99),
            Property("source", kPropertyTypeString, "phone")
        }),
        [](const PropertyList& properties) -> ReturnValue {
            auto& app = Application::GetInstance();
            auto text = properties["text"].value<std::string>();
            auto command = properties["command"].value<std::string>();
            auto threshold = properties["threshold"].value<int>();
            if (!app.GetAudioService().UpdateCustomWakeWord(command, text, threshold)) {
                throw std::runtime_error("Runtime custom wake word update failed");
            }
            app.NotifyDeviceShadowSettingsChanged("mcp_settings_changed");
            return app.GetAudioService().GetWakeWordConfigJson();
        });

    AddUserOnlyTool("self.display.show",
        "Show a structured device display frame. The frame_json argument must be a JSON object string using type=display, action=show and regions.status/expression/text.",
        PropertyList({
            Property("frame_json", kPropertyTypeString)
        }),
        [](const PropertyList& properties) -> ReturnValue {
            std::string error_message;
            if (!DeviceDisplayService::GetInstance().ShowFrameJson(properties["frame_json"].value<std::string>(), &error_message)) {
                throw std::runtime_error(error_message);
            }
            return true;
        });

    AddUserOnlyTool("self.display.clear",
        "Clear one or more device display regions. regions accepts a JSON array string or comma-separated names: status, expression, text.",
        PropertyList({
            Property("regions", kPropertyTypeString),
            Property("session_id", kPropertyTypeString, ""),
            Property("source", kPropertyTypeString, "")
        }),
        [](const PropertyList& properties) -> ReturnValue {
            std::string error_message;
            if (!DeviceDisplayService::GetInstance().ClearRegionsSpec(
                    properties["regions"].value<std::string>(),
                    properties["session_id"].value<std::string>(),
                    properties["source"].value<std::string>(),
                    &error_message)) {
                throw std::runtime_error(error_message);
            }
            return true;
        });

    AddUserOnlyTool("self.display.get_capabilities",
        "Get the device display domain capabilities, including supported regions, status icons and expressions.",
        PropertyList(),
        [](const PropertyList& properties) -> ReturnValue {
            return DeviceDisplayService::GetInstance().BuildCapabilitiesJson();
        });

    // Firmware upgrade
    AddUserOnlyTool("self.upgrade_firmware", "Upgrade firmware from a specific URL. This will download and install the firmware, then reboot the device.",
        PropertyList({
            Property("url", kPropertyTypeString, "The URL of the firmware binary file to download and install")
        }),
        [this](const PropertyList& properties) -> ReturnValue {
            auto url = properties["url"].value<std::string>();
            ESP_LOGI(TAG, "User requested firmware upgrade from URL: %s", url.c_str());
            
            auto& app = Application::GetInstance();
            app.Schedule([url, &app]() {
                bool success = app.UpgradeFirmware(url);
                if (!success) {
                    ESP_LOGE(TAG, "Firmware upgrade failed");
                }
            });
            
            return true;
        });

    // Display control
#ifdef HAVE_LVGL
    auto display = dynamic_cast<LvglDisplay*>(Board::GetInstance().GetDisplay());
    if (display) {
        AddUserOnlyTool("self.screen.get_info", "Information about the screen, including width, height, etc.",
            PropertyList(),
            [display](const PropertyList& properties) -> ReturnValue {
                cJSON *json = cJSON_CreateObject();
                cJSON_AddNumberToObject(json, "width", display->width());
                cJSON_AddNumberToObject(json, "height", display->height());
                if (dynamic_cast<OledDisplay*>(display)) {
                    cJSON_AddBoolToObject(json, "monochrome", true);
                } else {
                    cJSON_AddBoolToObject(json, "monochrome", false);
                }
                return json;
            });

#if CONFIG_LV_USE_SNAPSHOT
        AddUserOnlyTool("self.screen.snapshot", "Snapshot the screen and upload it to a specific URL",
            PropertyList({
                Property("url", kPropertyTypeString),
                Property("quality", kPropertyTypeInteger, 80, 1, 100)
            }),
            [display](const PropertyList& properties) -> ReturnValue {
                auto url = properties["url"].value<std::string>();
                auto quality = properties["quality"].value<int>();

                std::string jpeg_data;
                if (!display->SnapshotToJpeg(jpeg_data, quality)) {
                    throw std::runtime_error("Failed to snapshot screen");
                }

                ESP_LOGI(TAG, "Upload snapshot %u bytes to %s", jpeg_data.size(), url.c_str());
                
                // 构造multipart/form-data请求体
                std::string boundary = "----ESP32_SCREEN_SNAPSHOT_BOUNDARY";
                
                auto http = Board::GetInstance().GetNetwork()->CreateHttp(3);
                http->SetHeader("Content-Type", "multipart/form-data; boundary=" + boundary);
                if (!http->Open("POST", url)) {
                    throw std::runtime_error("Failed to open URL: " + url);
                }
                {
                    // 文件字段头部
                    std::string file_header;
                    file_header += "--" + boundary + "\r\n";
                    file_header += "Content-Disposition: form-data; name=\"file\"; filename=\"screenshot.jpg\"\r\n";
                    file_header += "Content-Type: image/jpeg\r\n";
                    file_header += "\r\n";
                    http->Write(file_header.c_str(), file_header.size());
                }

                // JPEG数据
                http->Write((const char*)jpeg_data.data(), jpeg_data.size());

                {
                    // multipart尾部
                    std::string multipart_footer;
                    multipart_footer += "\r\n--" + boundary + "--\r\n";
                    http->Write(multipart_footer.c_str(), multipart_footer.size());
                }
                http->Write("", 0);

                if (http->GetStatusCode() != 200) {
                    throw std::runtime_error("Unexpected status code: " + std::to_string(http->GetStatusCode()));
                }
                std::string result = http->ReadAll();
                http->Close();
                ESP_LOGI(TAG, "Snapshot screen result: %s", result.c_str());
                return true;
            });
        
        AddUserOnlyTool("self.screen.preview_image", "Preview an image on the screen",
            PropertyList({
                Property("url", kPropertyTypeString)
            }),
            [display](const PropertyList& properties) -> ReturnValue {
                auto url = properties["url"].value<std::string>();
                auto http = Board::GetInstance().GetNetwork()->CreateHttp(3);

                if (!http->Open("GET", url)) {
                    throw std::runtime_error("Failed to open URL: " + url);
                }
                int status_code = http->GetStatusCode();
                if (status_code != 200) {
                    throw std::runtime_error("Unexpected status code: " + std::to_string(status_code));
                }

                size_t content_length = http->GetBodyLength();
                char* data = (char*)heap_caps_malloc(content_length, MALLOC_CAP_8BIT);
                if (data == nullptr) {
                    throw std::runtime_error("Failed to allocate memory for image: " + url);
                }
                size_t total_read = 0;
                while (total_read < content_length) {
                    int ret = http->Read(data + total_read, content_length - total_read);
                    if (ret < 0) {
                        heap_caps_free(data);
                        throw std::runtime_error("Failed to download image: " + url);
                    }
                    if (ret == 0) {
                        break;
                    }
                    total_read += ret;
                }
                http->Close();

                auto image = std::make_unique<LvglAllocatedImage>(data, content_length);
                display->SetPreviewImage(std::move(image));
                return true;
            });
#endif // CONFIG_LV_USE_SNAPSHOT
    }
#endif // HAVE_LVGL

    // Assets download url (always registered — Settings storage works regardless of partition layout)
    AddUserOnlyTool("self.assets.set_download_url", "Set the download url for the assets",
            PropertyList({
                Property("url", kPropertyTypeString)
            }),
            [](const PropertyList& properties) -> ReturnValue {
                auto url = properties["url"].value<std::string>();
                Settings settings("assets", true);
                settings.SetString("download_url", url);
                return true;
            });
}

void McpServer::AddTool(McpTool* tool) {
    // Prevent adding duplicate tools
    if (std::find_if(tools_.begin(), tools_.end(), [tool](const McpTool* t) { return t->name() == tool->name(); }) != tools_.end()) {
        ESP_LOGW(TAG, "Tool %s already added", tool->name().c_str());
        return;
    }

    ESP_LOGI(TAG, "Add tool: %s%s", tool->name().c_str(), tool->user_only() ? " [user]" : "");
    tools_.push_back(tool);
}

void McpServer::AddTool(const std::string& name, const std::string& description, const PropertyList& properties, std::function<ReturnValue(const PropertyList&)> callback) {
    AddTool(new McpTool(name, description, properties, callback));
}

void McpServer::AddUserOnlyTool(const std::string& name, const std::string& description, const PropertyList& properties, std::function<ReturnValue(const PropertyList&)> callback) {
    auto tool = new McpTool(name, description, properties, callback);
    tool->set_user_only(true);
    AddTool(tool);
}

bool McpServer::HasTool(const std::string& name) const {
    return FindTool(name) != nullptr;
}

bool McpServer::CallLocalTool(const std::string& name, const cJSON* tool_arguments, std::string& error_message) {
    auto tool = FindTool(name);
    if (tool == nullptr) {
        error_message = "Unknown tool: " + name;
        return false;
    }

    PropertyList arguments;
    if (!BuildToolArguments(tool, tool_arguments, arguments, error_message)) {
        return false;
    }

    try {
        auto return_value = tool->Invoke(arguments);
        if (std::holds_alternative<bool>(return_value) && !std::get<bool>(return_value)) {
            error_message = "MCP tool returned false: " + name;
            return false;
        }
        ReleaseReturnValue(return_value);
        return true;
    } catch (const std::exception& e) {
        error_message = e.what();
        return false;
    }
}

void McpServer::ParseMessage(const std::string& message) {
    cJSON* json = cJSON_Parse(message.c_str());
    if (json == nullptr) {
        ESP_LOGE(TAG, "Failed to parse MCP message: %s", message.c_str());
        return;
    }
    ParseMessage(json);
    cJSON_Delete(json);
}

void McpServer::ParseCapabilities(const cJSON* capabilities) {
    auto vision = cJSON_GetObjectItem(capabilities, "vision");
    if (cJSON_IsObject(vision)) {
        auto url = cJSON_GetObjectItem(vision, "url");
        auto token = cJSON_GetObjectItem(vision, "token");
        if (cJSON_IsString(url)) {
            auto camera = Board::GetInstance().GetCamera();
            if (camera) {
                std::string url_str = std::string(url->valuestring);
                std::string token_str;
                if (cJSON_IsString(token)) {
                    token_str = std::string(token->valuestring);
                }
                camera->SetExplainUrl(url_str, token_str);
            }
        }
    }
}

void McpServer::ParseMessage(const cJSON* json) {
    // Check JSONRPC version
    auto version = cJSON_GetObjectItem(json, "jsonrpc");
    if (version == nullptr || !cJSON_IsString(version) || strcmp(version->valuestring, "2.0") != 0) {
        ESP_LOGE(TAG, "Invalid JSONRPC version: %s", version ? version->valuestring : "null");
        return;
    }
    
    // Check method
    auto method = cJSON_GetObjectItem(json, "method");
    if (method == nullptr || !cJSON_IsString(method)) {
        ESP_LOGE(TAG, "Missing method");
        return;
    }
    
    auto method_str = std::string(method->valuestring);
    if (method_str.find("notifications") == 0) {
        return;
    }
    
    // Check params
    auto params = cJSON_GetObjectItem(json, "params");
    if (params != nullptr && !cJSON_IsObject(params)) {
        ESP_LOGE(TAG, "Invalid params for method: %s", method_str.c_str());
        return;
    }

    auto id = cJSON_GetObjectItem(json, "id");
    if (id == nullptr || !cJSON_IsNumber(id)) {
        ESP_LOGE(TAG, "Invalid id for method: %s", method_str.c_str());
        return;
    }
    auto id_int = id->valueint;
    
    if (method_str == "initialize") {
        if (cJSON_IsObject(params)) {
            auto capabilities = cJSON_GetObjectItem(params, "capabilities");
            if (cJSON_IsObject(capabilities)) {
                ParseCapabilities(capabilities);
            }
        }
        auto app_desc = esp_app_get_description();
        std::string message = "{\"protocolVersion\":\"2024-11-05\",\"capabilities\":{\"tools\":{}},\"serverInfo\":{\"name\":\"" BOARD_NAME "\",\"version\":\"";
        message += app_desc->version;
        message += "\"}}";
        ReplyResult(id_int, message);
    } else if (method_str == "tools/list") {
        std::string cursor_str = "";
        bool list_user_only_tools = false;
        if (params != nullptr) {
            auto cursor = cJSON_GetObjectItem(params, "cursor");
            if (cJSON_IsString(cursor)) {
                cursor_str = std::string(cursor->valuestring);
            }
            auto with_user_tools = cJSON_GetObjectItem(params, "withUserTools");
            if (cJSON_IsBool(with_user_tools)) {
                list_user_only_tools = with_user_tools->valueint == 1;
            }
        }
        GetToolsList(id_int, cursor_str, list_user_only_tools);
    } else if (method_str == "tools/call") {
        if (!cJSON_IsObject(params)) {
            ESP_LOGE(TAG, "tools/call: Missing params");
            ReplyError(id_int, "Missing params");
            return;
        }
        auto tool_name = cJSON_GetObjectItem(params, "name");
        if (!cJSON_IsString(tool_name)) {
            ESP_LOGE(TAG, "tools/call: Missing name");
            ReplyError(id_int, "Missing name");
            return;
        }
        auto tool_arguments = cJSON_GetObjectItem(params, "arguments");
        if (tool_arguments != nullptr && !cJSON_IsObject(tool_arguments)) {
            ESP_LOGE(TAG, "tools/call: Invalid arguments");
            ReplyError(id_int, "Invalid arguments");
            return;
        }
        DoToolCall(id_int, std::string(tool_name->valuestring), tool_arguments);
    } else {
        ESP_LOGE(TAG, "Method not implemented: %s", method_str.c_str());
        ReplyError(id_int, "Method not implemented: " + method_str);
    }
}

void McpServer::ReplyResult(int id, const std::string& result) {
    std::string payload = "{\"jsonrpc\":\"2.0\",\"id\":";
    payload += std::to_string(id) + ",\"result\":";
    payload += result;
    payload += "}";
    ESP_LOGD(TAG, "tools/call reply result: id=%d bytes=%u", id, static_cast<unsigned>(payload.size()));
    Application::GetInstance().SendMcpMessage(payload);
}

void McpServer::ReplyError(int id, const std::string& message) {
    std::string payload = "{\"jsonrpc\":\"2.0\",\"id\":";
    payload += std::to_string(id);
    payload += ",\"error\":{\"message\":\"";
    payload += message;
    payload += "\"}}";
    ESP_LOGW(TAG, "tools/call reply error: id=%d message=%s", id, message.c_str());
    Application::GetInstance().SendMcpMessage(payload);
}

void McpServer::GetToolsList(int id, const std::string& cursor, bool list_user_only_tools) {
    const int max_payload_size = 8000;
    std::string json = "{\"tools\":[";
    
    bool found_cursor = cursor.empty();
    auto it = tools_.begin();
    std::string next_cursor = "";
    
    while (it != tools_.end()) {
        // 如果我们还没有找到起始位置，继续搜索
        if (!found_cursor) {
            if ((*it)->name() == cursor) {
                found_cursor = true;
            } else {
                ++it;
                continue;
            }
        }

        if (!list_user_only_tools && (*it)->user_only()) {
            ++it;
            continue;
        }
        
        // 添加tool前检查大小
        std::string tool_json = (*it)->to_json() + ",";
        if (json.length() + tool_json.length() + 30 > max_payload_size) {
            // 如果添加这个tool会超出大小限制，设置next_cursor并退出循环
            next_cursor = (*it)->name();
            break;
        }
        
        json += tool_json;
        ++it;
    }
    
    if (json.back() == ',') {
        json.pop_back();
    }
    
    if (json.back() == '[' && !tools_.empty()) {
        // 如果没有添加任何tool，返回错误
        ESP_LOGE(TAG, "tools/list: Failed to add tool %s because of payload size limit", next_cursor.c_str());
        ReplyError(id, "Failed to add tool " + next_cursor + " because of payload size limit");
        return;
    }

    if (next_cursor.empty()) {
        json += "]}";
    } else {
        json += "],\"nextCursor\":\"" + next_cursor + "\"}";
    }
    
    ReplyResult(id, json);
}

void McpServer::DoToolCall(int id, const std::string& tool_name, const cJSON* tool_arguments) {
    auto tool = FindTool(tool_name);
    if (tool == nullptr) {
        ESP_LOGE(TAG, "tools/call: Unknown tool: %s", tool_name.c_str());
        ReplyError(id, "Unknown tool: " + tool_name);
        return;
    }

    PropertyList arguments;
    std::string error_message;
    if (!BuildToolArguments(tool, tool_arguments, arguments, error_message)) {
        ESP_LOGE(TAG, "tools/call: %s", error_message.c_str());
        ReplyError(id, error_message);
        return;
    }

    ESP_LOGI(TAG, "tools/call received: id=%d tool=%s inline=%d",
             id,
             tool_name.c_str(),
             IsInlineToolCall(tool_name) ? 1 : 0);

    if (IsInlineToolCall(tool_name)) {
        ExecuteToolCall(id, tool, tool_name, arguments, "inline");
        return;
    }

    if (IsBackgroundCameraToolCall(tool_name, arguments)) {
        if (background_camera_tool_in_flight.exchange(true)) {
            ESP_LOGW(TAG, "tools/call background rejected busy: id=%d tool=%s", id, tool_name.c_str());
            ReplyError(id, "camera_busy");
            return;
        }
        auto context = new (std::nothrow) BackgroundToolCallContext{
            this,
            id,
            tool,
            tool_name,
            std::move(arguments),
        };
        if (context == nullptr) {
            background_camera_tool_in_flight.store(false);
            ReplyError(id, "background camera task allocation failed");
            return;
        }
        BaseType_t created = xTaskCreatePinnedToCore(
            &McpServer::BackgroundToolTaskEntry,
            "mcp_bg_tool",
            kBackgroundToolTaskStackWords,
            context,
            kBackgroundToolTaskPriority,
            nullptr,
            kBackgroundToolTaskCore);
        if (created != pdPASS) {
            delete context;
            background_camera_tool_in_flight.store(false);
            ReplyError(id, "background camera task creation failed");
            return;
        }
        ESP_LOGI(TAG, "tools/call background scheduled: id=%d tool=%s", id, tool_name.c_str());
        return;
    }

    // Use main thread to call the tool
    auto& app = Application::GetInstance();
    app.Schedule([this, id, tool, tool_name, arguments = std::move(arguments)]() {
        ExecuteToolCall(id, tool, tool_name, arguments, "scheduled");
    });
}

void McpServer::ExecuteToolCall(int id, McpTool* tool, const std::string& tool_name, const PropertyList& arguments, const char* mode) {
    try {
        ESP_LOGI(TAG, "tools/call %s executing: id=%d tool=%s", mode, id, tool_name.c_str());
        ReplyResult(id, tool->Call(arguments));
        ESP_LOGI(TAG, "tools/call %s completed: id=%d tool=%s", mode, id, tool_name.c_str());
    } catch (const std::exception& e) {
        ESP_LOGE(TAG, "tools/call %s failed: id=%d tool=%s error=%s",
                 mode,
                 id,
                 tool_name.c_str(),
                 e.what());
        ReplyError(id, e.what());
    }
}

void McpServer::BackgroundToolTaskEntry(void* arg) {
    std::unique_ptr<BackgroundToolCallContext> context(static_cast<BackgroundToolCallContext*>(arg));
    context->server->ExecuteToolCall(
        context->id,
        context->tool,
        context->tool_name,
        context->arguments,
        "background");
    if (context->tool_name == "self.camera.take_photo") {
        background_camera_tool_in_flight.store(false);
    }
    vTaskDelete(nullptr);
}

McpTool* McpServer::FindTool(const std::string& tool_name) const {
    auto tool_iter = std::find_if(tools_.begin(), tools_.end(),
        [&tool_name](const McpTool* tool) {
            return tool->name() == tool_name;
        });
    return tool_iter == tools_.end() ? nullptr : *tool_iter;
}

bool McpServer::BuildToolArguments(const McpTool* tool, const cJSON* tool_arguments, PropertyList& arguments,
    std::string& error_message) const {
    arguments = tool->properties();
    try {
        for (auto& argument : arguments) {
            bool found = false;
            if (cJSON_IsObject(tool_arguments)) {
                auto value = cJSON_GetObjectItem(tool_arguments, argument.name().c_str());
                if (argument.type() == kPropertyTypeBoolean && cJSON_IsBool(value)) {
                    argument.set_value<bool>(value->valueint == 1);
                    found = true;
                } else if (argument.type() == kPropertyTypeInteger && cJSON_IsNumber(value)) {
                    argument.set_value<int>(value->valueint);
                    found = true;
                } else if (argument.type() == kPropertyTypeString && cJSON_IsString(value)) {
                    argument.set_value<std::string>(value->valuestring);
                    found = true;
                }
            }

            if (!argument.has_default_value() && !found) {
                error_message = "Missing valid argument: " + argument.name();
                return false;
            }
        }
    } catch (const std::exception& e) {
        error_message = e.what();
        return false;
    }

    return true;
}

void McpServer::ReleaseReturnValue(ReturnValue& return_value) const {
    if (std::holds_alternative<cJSON*>(return_value)) {
        cJSON_Delete(std::get<cJSON*>(return_value));
    } else if (std::holds_alternative<ImageContent*>(return_value)) {
        delete std::get<ImageContent*>(return_value);
    }
}
