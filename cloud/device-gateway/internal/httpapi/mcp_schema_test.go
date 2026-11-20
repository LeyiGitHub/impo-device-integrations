package httpapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDecodeMCPToolPageNormalizesLegacyAdditionalProperties(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire string
		want any
	}{
		{"legacy false", `"false"`, false},
		{"legacy true", `"true"`, true},
		{"boolean false", `false`, false},
		{"boolean true", `true`, true},
		{"schema", `{"type":"string"}`, map[string]any{"type": "string"}},
		{"invalid value remains invalid", `"FALSE"`, "FALSE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var page map[string]any
			if err := json.Unmarshal([]byte(`{"tools":[{"name":"ls.set_volume","inputSchema":{"type":"object","required":["intent"],"properties":{"intent":{"type":"string","enum":["set","adjustUp","adjustDown"]},"value":{"type":"string"},"additionalProperties":{"type":"string","default":"false"}},"additionalProperties":`+tc.wire+`}}]}`), &page); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(page)
			tools, next, err := decodeMCPToolPage(page)
			if err != nil || next != "" || len(tools) != 1 {
				t.Fatalf("decode catalog: tools=%v next=%q err=%v", tools, next, err)
			}
			schema := tools[0].InputSchema
			if !reflect.DeepEqual(schema["additionalProperties"], tc.want) {
				t.Fatalf("additionalProperties=%#v, want %#v", schema["additionalProperties"], tc.want)
			}
			properties := schema["properties"].(map[string]any)
			if properties["additionalProperties"].(map[string]any)["default"] != "false" || !reflect.DeepEqual(schema["required"], []any{"intent"}) {
				t.Fatal("normalization changed a property definition or required fields")
			}
			after, _ := json.Marshal(page)
			if string(before) != string(after) {
				t.Fatal("normalization mutated the received catalog")
			}
		})
	}
}

func TestNormalizeMCPToolSchemaPreservesMissingAdditionalProperties(t *testing.T) {
	for _, schema := range []map[string]any{nil, {"type": "object"}} {
		if _, added := normalizeMCPToolSchema(schema)["additionalProperties"]; added {
			t.Fatal("normalization added an undeclared restriction")
		}
	}
}
