listenai_library_named(wangdaozhang-impo-native)
listenai_library_sources(native_bridge.c network_bridge.c)
target_include_directories(wangdaozhang-impo-native PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/../services
    ${CMAKE_CURRENT_SOURCE_DIR}/../../../src/middleware/kv
    ${CMAKE_CURRENT_SOURCE_DIR}/../../../src/middleware/system)
target_compile_definitions(wangdaozhang-impo-native PRIVATE
    IMPO_NATIVE_MEDIA_ORIGIN="${IMPO_NATIVE_MEDIA_ORIGIN}"
    IMPO_NATIVE_NETWORK_HOST="${IMPO_NATIVE_NETWORK_HOST}")
