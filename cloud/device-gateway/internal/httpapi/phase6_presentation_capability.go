package httpapi

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"device-gateway/internal/robot"
)

const devicePresentationMetaKey = "lifelike.presentation"

type devicePresentationBinding struct {
	Cooldown          time.Duration
	RepeatWindow      time.Duration
	Kind              string
	ToolName          string
	Argument          string
	DurationArgument  string
	IntensityArgument string
	Values            map[string]any
	Tool              MCPTool
}

type devicePresentationAction struct {
	Cooldown     time.Duration
	RepeatWindow time.Duration
	Kind         string
	Semantic     string
	ToolName     string
	Arguments    map[string]any
}

// devicePresentationBindings reads the application-facing semantics advertised
// by the device. Runtime only sees these semantic capabilities; private MCP
// tool names and argument shapes remain inside Gateway.
func (s *Session) devicePresentationBindings() []devicePresentationBinding {
	if s == nil {
		return nil
	}
	snapshot := s.capabilitySnapshot()
	bindings := make([]devicePresentationBinding, 0)
	for _, tool := range snapshot.Tools {
		bindings = append(bindings, presentationBindingsFromTool(tool)...)
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].Kind == bindings[j].Kind {
			return bindings[i].ToolName < bindings[j].ToolName
		}
		return bindings[i].Kind < bindings[j].Kind
	})
	return bindings
}

func presentationBindingsFromTool(tool MCPTool) []devicePresentationBinding {
	raw := cloneMCPMap(tool.Meta)
	entry, ok := raw[devicePresentationMetaKey]
	if !ok {
		return nil
	}
	container, ok := entry.(map[string]any)
	if !ok {
		return nil
	}
	items, _ := container["bindings"].([]any)
	if len(items) == 0 {
		items = []any{container}
	}
	bindings := make([]devicePresentationBinding, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		kind := normalizePresentationKind(robot.StringFromAny(item["kind"]))
		argument := strings.TrimSpace(robot.StringFromAny(item["argument"]))
		if kind == "" || argument == "" || !toolSchemaHasProperty(tool, argument) {
			continue
		}
		cooldown, validCooldown := presentationMetadataDuration(item["cooldown_ms"])
		repeatWindow, validRepeat := presentationMetadataDuration(item["repeat_window_ms"])
		if !validCooldown || !validRepeat {
			continue
		}
		binding := devicePresentationBinding{
			Cooldown:     cooldown,
			RepeatWindow: repeatWindow,
			Kind:         kind, ToolName: tool.Name, Argument: argument, Tool: tool,
			DurationArgument:  validOptionalToolArgument(tool, robot.StringFromAny(item["duration_argument"])),
			IntensityArgument: validOptionalToolArgument(tool, robot.StringFromAny(item["intensity_argument"])),
			Values:            normalizePresentationValues(item["values"]),
		}
		if len(binding.Values) == 0 {
			binding.Values = identityPresentationValues(tool, argument)
		}
		if len(binding.Values) == 0 {
			continue
		}
		bindings = append(bindings, binding)
	}
	return bindings
}

func normalizePresentationKind(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "screen_expression":
		return "screen_expression"
	case "motion_cue":
		return "motion_cue"
	case "device_effect":
		return "device_effect"
	default:
		return ""
	}
}

func normalizePresentationValues(value any) map[string]any {
	raw, _ := value.(map[string]any)
	values := make(map[string]any, len(raw))
	for semantic, physical := range raw {
		key := normalizePresentationSemantic(semantic)
		if key == "" || physical == nil {
			continue
		}
		values[key] = physical
	}
	return values
}

func identityPresentationValues(tool MCPTool, argument string) map[string]any {
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	property, _ := properties[argument].(map[string]any)
	values, _ := property["enum"].([]any)
	result := make(map[string]any, len(values))
	for _, value := range values {
		semantic := normalizePresentationSemantic(robot.StringFromAny(value))
		if semantic != "" {
			result[semantic] = value
		}
	}
	return result
}

func normalizePresentationSemantic(value string) string {
	return strings.ToUpper(strings.TrimSpace(value))
}

func validOptionalToolArgument(tool MCPTool, value string) string {
	value = strings.TrimSpace(value)
	if value != "" && toolSchemaHasProperty(tool, value) {
		return value
	}
	return ""
}

func toolSchemaHasProperty(tool MCPTool, name string) bool {
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	return schemaHasProperty(properties, strings.TrimSpace(name))
}

func (s *Session) presentationCapabilities(kind string) []string {
	seen := map[string]struct{}{}
	for _, binding := range s.devicePresentationBindings() {
		if binding.Kind != kind {
			continue
		}
		for value := range binding.Values {
			seen[value] = struct{}{}
		}
	}
	values := make([]string, 0, len(seen))
	for value := range seen {
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}

func (s *Session) presentationAction(kind, semantic string, intensity float64, duration time.Duration) (devicePresentationAction, bool) {
	semantic = normalizePresentationSemantic(semantic)
	for _, binding := range s.devicePresentationBindings() {
		if binding.Kind != kind {
			continue
		}
		physical, ok := binding.Values[semantic]
		if !ok {
			continue
		}
		arguments := map[string]any{binding.Argument: physical}
		if binding.DurationArgument != "" && duration > 0 {
			arguments[binding.DurationArgument] = duration.Milliseconds()
		}
		if binding.IntensityArgument != "" {
			arguments[binding.IntensityArgument] = intensity
		}
		return devicePresentationAction{
			Cooldown: binding.Cooldown, RepeatWindow: max(duration, binding.RepeatWindow),
			Kind: kind, Semantic: semantic, ToolName: binding.ToolName, Arguments: arguments,
		}, true
	}
	return devicePresentationAction{}, false
}

func presentationMetadataDuration(value any) (time.Duration, bool) {
	if value == nil {
		return 0, true
	}
	ms, err := strconv.ParseFloat(fmt.Sprint(value), 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 || ms > float64((24*time.Hour).Milliseconds()) {
		return 0, false
	}
	// Never silently shorten a device's declared safety cooldown.
	return time.Duration(math.Ceil(ms)) * time.Millisecond, true
}
