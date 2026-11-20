# Keep the mobile bridge control path responsive under camera and ReSpeaker load.
#
# The ESP-IDF component manager regenerates managed_components, so patch the
# downloaded esp-ml307 TCP source during CMake configure instead of committing
# generated component contents.
set(_esp_ml307_tcp_source "${CMAKE_SOURCE_DIR}/managed_components/78__esp-ml307/src/esp/esp_tcp.cc")

if(EXISTS "${_esp_ml307_tcp_source}")
    file(READ "${_esp_ml307_tcp_source}" _esp_ml307_tcp_content)
    set(_esp_ml307_tcp_before "}, \"tcp_receive\", 4096, this, 1, &receive_task_handle_);")
    set(_esp_ml307_tcp_after "}, \"tcp_receive\", 4096, this, 7, &receive_task_handle_);")

    if(_esp_ml307_tcp_content MATCHES "tcp_receive\", 4096, this, 1,")
        string(REPLACE
            "${_esp_ml307_tcp_before}"
            "${_esp_ml307_tcp_after}"
            _esp_ml307_tcp_patched
            "${_esp_ml307_tcp_content}")
        file(WRITE "${_esp_ml307_tcp_source}" "${_esp_ml307_tcp_patched}")
        message(STATUS "Patched esp-ml307 tcp_receive task priority to 7")
    elseif(_esp_ml307_tcp_content MATCHES "tcp_receive\", 4096, this, 7,")
        message(STATUS "esp-ml307 tcp_receive task priority already patched")
    else()
        message(WARNING "Unable to patch esp-ml307 tcp_receive priority; source shape changed")
    endif()
else()
    message(STATUS "esp-ml307 TCP source not available yet; skipping priority patch")
endif()
