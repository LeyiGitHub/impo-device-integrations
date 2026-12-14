/* Product resources verified against this ball's original full flash backup.
 * The acoustic engine reads the retained ROMFS and checks both SHA256 values.
 */
#include "FreeRTOS.h"
#include "task.h"
#include "gadget_voice.h"
#include "impo_arcs_mini.h"
#include "yunbao_wake.h"

static const char *const keywords[] = {
    "hei1 qiu2 qiu2", "hei1 xiao3 qiu2", "ni3 hao3 qiu2 qiu2", "ni3 hao3 xiao3 qiu2",
    "嘿球球", "嘿小球", "你好球球", "你好小球"
};
static const impo_arcs_mini_product_t product = {
    .id = "motutu", .display_name = "球球（摩突突）", .model_id = "motutu-v2.1-native",
    .product_id = "185cf36b-c812-4cc8-b082-7b373123ea84",
    .continuous_dialogue = true,
    .wake = { .enabled = true, .label = "嘿球球", .keywords = keywords,
        .keyword_count = sizeof(keywords) / sizeof(keywords[0]),
        .model_file = "cae_esr.bin", .wrap_file = "wrap.json",
        .model_sha256 = {0x44,0x32,0x1b,0xde,0x7d,0x0a,0xc3,0x73,0x26,0xfe,0x97,0x2f,0xc5,0xab,0xbd,0x6f,0xfd,0x72,0xa6,0x80,0xb5,0xba,0xa1,0xdf,0xb7,0xbe,0x89,0xf0,0x2b,0x12,0x24,0x44},
        .wrap_sha256 = {0xea,0x48,0x0e,0xb9,0x3e,0x7c,0x9c,0x97,0x36,0x5f,0xdf,0xf5,0xf0,0x23,0x11,0xc3,0xe1,0x83,0xbc,0xe5,0x44,0xa2,0x45,0x7e,0x4e,0x10,0xc4,0x95,0x4c,0x1b,0x2f,0xad} }
};
const impo_arcs_mini_product_t *impo_arcs_mini_product(void) { return &product; }
int impo_arcs_mini_interrupt_conversation(void) { return -1; }
static void configure_task(void *unused)
{
    (void)unused;
    vTaskDelay(pdMS_TO_TICKS(2000));
    gadget_voice_set_continuous(true);
    yunbao_wake_start();
    vTaskDelete(NULL);
}
int motutu_local_start(void)
{
    return xTaskCreate(configure_task, "motutu_local", 2048 / sizeof(StackType_t),
                       NULL, 2, NULL) == pdPASS ? 0 : -1;
}
