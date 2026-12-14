# SPDX-License-Identifier: MIT
if(NOT IMPO_PRODUCT_DIR OR NOT EXISTS "${IMPO_PRODUCT_DIR}/impo_product_config.h")
    message(FATAL_ERROR "Generate a product with tools/build.py --product before building")
endif()
listenai_library_named(impo_arcs_mini)
listenai_include_directories(${CMAKE_CURRENT_SOURCE_DIR}/include ${IMPO_PRODUCT_DIR})
listenai_library_sources(src/impo_arcs_mini.c src/impo_arcs_wake_resources.c
                        src/impo_arcs_firmware_compat.c src/impo_arcs_boot_handoff.c
                        src/impo_arcs_voice_shell.c src/impo_arcs_reply_probe.c
                        src/impo_arcs_receipt.c src/impo_arcs_companion.c
                        src/impo_arcs_image.c src/impo_arcs_image_decode.c
                        src/impo_arcs_camera_encode.c src/impo_arcs_avatar.c src/impo_arcs_wifi.c)
# Reuse the pinned official renderer; only its two grids move to PSRAM.
set(IMPO_ROBIN_SOURCE ${CMAKE_CURRENT_SOURCE_DIR}/../../../esp32/avatar/impo_pixel.c)
set_source_files_properties(${IMPO_ROBIN_SOURCE} PROPERTIES COMPILE_DEFINITIONS IMPO_PIXEL_DYNAMIC_BUFFERS=1)
listenai_library_sources(${IMPO_ROBIN_SOURCE})
# Vendor versions 0.1.6/0.1.8 log plaintext Wi-Fi passwords, even at error
# level. Compile reviewed, log-only redacted copies and retain diagnostics.
# The external SDK mount remains read-only and byte-for-byte unchanged.
function(impo_redact_wifi_logs)
    set(IMPO_WIFI_SAFE_DIR ${CMAKE_BINARY_DIR}/impo-wifi-safe)
    execute_process(COMMAND python3 ${CMAKE_CURRENT_FUNCTION_LIST_DIR}/tools/redact_wifi_logs.py
        $ENV{ARCS_BASE} ${IMPO_WIFI_SAFE_DIR} RESULT_VARIABLE IMPO_WIFI_REDACT_RESULT)
    if(NOT IMPO_WIFI_REDACT_RESULT EQUAL 0)
        message(FATAL_ERROR "Could not redact vendor Wi-Fi credential logs")
    endif()
    get_target_property(IMPO_WIFI_SOURCES wifi_manager SOURCES)
    set(IMPO_WIFI_SAFE_SOURCES)
    set(IMPO_WIFI_REPLACEMENTS 0)
    foreach(SOURCE IN LISTS IMPO_WIFI_SOURCES)
        if(SOURCE MATCHES "(^|/)src/(wifi_manager|wifi_manager_storage)\\.c$")
            get_filename_component(LEAF ${SOURCE} NAME)
            list(APPEND IMPO_WIFI_SAFE_SOURCES ${IMPO_WIFI_SAFE_DIR}/${LEAF})
            math(EXPR IMPO_WIFI_REPLACEMENTS "${IMPO_WIFI_REPLACEMENTS}+1")
        else()
            list(APPEND IMPO_WIFI_SAFE_SOURCES ${SOURCE})
        endif()
    endforeach()
    if(NOT IMPO_WIFI_REPLACEMENTS EQUAL 2)
        message(FATAL_ERROR "Vendor Wi-Fi source list changed; review credential redaction")
    endif()
    set_property(TARGET wifi_manager PROPERTY SOURCES ${IMPO_WIFI_SAFE_SOURCES})
    target_include_directories(wifi_manager PRIVATE $ENV{ARCS_BASE}/modules/wifi_manager/src)
endfunction()
# Vendor modules are added by listenai_add_executable after the board.
cmake_language(DEFER DIRECTORY ${CMAKE_SOURCE_DIR} CALL impo_redact_wifi_logs)
# Keep the ESP32 UI headers private to these sources: its impo_link.h must
# never shadow the ARCS Link header used by voice and speech.
set_source_files_properties(${IMPO_ROBIN_SOURCE} ${CMAKE_CURRENT_SOURCE_DIR}/src/impo_arcs_avatar.c
    PROPERTIES INCLUDE_DIRECTORIES ${CMAKE_CURRENT_SOURCE_DIR}/../../../esp32/components/impo)
# 0.1.8's recovery API links boot_flash.c into applications. Its flash-critical
# section must join the SDK's startup-copied SRAM text, not execute from XIP.
# The section is absent in 0.1.6; the same relocation is then empty.
listenai_code_relocate(SECTIONS .boot_f.ramcode LOCATION SRAM_TEXT)
if(IMPO_APP_DIR)
    add_subdirectory(${IMPO_APP_DIR} ${CMAKE_BINARY_DIR}/impo_application)
else()
    listenai_library_sources(src/default_app.c)
endif()
