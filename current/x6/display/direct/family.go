package main

import (
	_ "embed"
	"encoding/json"
)

//go:embed capabilities.json
var familyCapabilities []byte

// The same schema file feeds runtime registration and the cloud development manifest.
func addFamilyCommands(commands obj) {
	var definitions []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Parameters  struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(familyCapabilities, &definitions); err != nil {
		panic("invalid embedded family schema")
	}
	for _, definition := range definitions {
		required, optional := obj{}, obj{}
		names := map[string]bool{}
		for _, name := range definition.Parameters.Required {
			names[name] = true
		}
		for name, schema := range definition.Parameters.Properties {
			if names[name] {
				required[name] = schema
			} else {
				optional[name] = schema
			}
		}
		commands[definition.Name] = obj{"description": definition.Description, "required": required, "optional": optional}
	}
}
