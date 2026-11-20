#include <stdbool.h>
#include <errno.h>
#include <stdint.h>
#include <string.h>

#include "cJSON.h"
#include "mcp.h"
#include "service_voice_action.h"

static cJSON *dog_action_list(const char *name)
{
    cJSON *tool = mcp_tool_list_info_create_default(
        name, "机械狗动作控制。用户要求机械狗运动、停止或表演时调用。"
              "action 使用设备现有 DOG_* 动作码，params 沿用 action_list 格式。"
              "DOG_HANDSTAND 是倒立表演，DOG_FRONTFLIP 是翻跟头，DOG_BACKFLIP 是后空翻。"
              "动作进入设备原有队列；接受请求不代表动作已完成，设备保留安全检查。");
    if (tool == NULL) return NULL;

    cJSON *action = cJSON_CreateObject();
    cJSON *codes = cJSON_CreateArray();
    if (action == NULL || codes == NULL) {
        cJSON_Delete(action);
        cJSON_Delete(codes);
        cJSON_Delete(tool);
        return NULL;
    }
    cJSON_AddStringToObject(action, "type", "string");
    cJSON_AddStringToObject(action, "description", "设备支持的现有动作码；DOG_STOP 清空队列并停止当前运动。");
    for (uint32_t i = 0U; ; ++i) {
        const char *code = service_voice_action_cloud_code_at(i);
        if (code == NULL) break;
        cJSON *value = cJSON_CreateString(code);
        if (value == NULL) {
            cJSON_Delete(action);
            cJSON_Delete(codes);
            cJSON_Delete(tool);
            return NULL;
        }
        cJSON_AddItemToArray(codes, value);
    }
    cJSON_AddItemToObject(action, "enum", codes);
    mcp_tool_info_add_json_property(tool, "action", action, true);
    const char *params_description =
        "沿用动作原有参数，无参数时省略。普通移动支持 SPEED、cycles/COUNT/TIME；"
        "转向可用 ANGLE；握手可用 HAND；转圈可用 DIRECTION。"
        "表演动作保持固定时间轴；DISTANCE 历史兼容含义为步态周期数，并非物理距离。";
    mcp_tool_info_add_property(tool, "params", params_description, "object", false);
    mcp_tool_info_add_property(tool, "parameters", "params 的兼容字段；两者同时存在时 parameters 优先。",
                               "object", false);
    /* The shared helper historically emits the string "false" here. */
    cJSON *schema = cJSON_GetObjectItemCaseSensitive(tool, "inputSchema");
    cJSON_ReplaceItemInObjectCaseSensitive(schema, "additionalProperties", cJSON_CreateFalse());
    return tool;
}

static cJSON *dog_action_result(const char *name, int error)
{
    cJSON *result = mcp_tool_call_result_create(name);
    cJSON *content = cJSON_CreateArray();
    cJSON *item = cJSON_CreateObject();
    if (result == NULL || content == NULL || item == NULL) {
        cJSON_Delete(result);
        cJSON_Delete(content);
        cJSON_Delete(item);
        return NULL;
    }
    cJSON_AddStringToObject(item, "type", "text");
    cJSON_AddStringToObject(item, "text", error == 0 ? "动作请求已接受，实际执行由设备队列和安全检查决定。"
                                                    : "动作请求被设备拒绝。请检查动作码、参数、设备状态或队列容量。");
    cJSON_AddItemToArray(content, item);
    cJSON_AddItemToObject(result, "content", content);
    cJSON_AddBoolToObject(result, "isError", error != 0);
    if (error != 0) cJSON_AddNumberToObject(result, "errorCode", error);
    return result;
}

static cJSON *dog_action_call(const char *id, const char *name, cJSON *args)
{
    (void)id;
    const char *code = cJSON_GetStringValue(cJSON_GetObjectItemCaseSensitive(args, "action"));
    service_v2_gait_action_t motion;
    if (!cJSON_IsObject(args) || !service_voice_action_from_cloud_code(code, &motion)) {
        return dog_action_result(name, -EINVAL);
    }
    const cJSON *params = cJSON_GetObjectItemCaseSensitive(args, "params");
    const cJSON *parameters = cJSON_GetObjectItemCaseSensitive(args, "parameters");
    if ((params != NULL && !cJSON_IsObject(params)) ||
        (parameters != NULL && !cJSON_IsObject(parameters))) {
        return dog_action_result(name, -EINVAL);
    }
    char *json = cJSON_PrintUnformatted(args);
    if (json == NULL) return dog_action_result(name, -ENOMEM);
    int ret = service_voice_action_submit_json(json, (uint32_t)strlen(json) + 1U);
    cJSON_free(json);
    return dog_action_result(name, ret);
}

MCP_TOOL_DEFINE(ls.dog_action, dog_action_list, dog_action_call);
