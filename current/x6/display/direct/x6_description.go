package main

import (
	_ "embed"
	"encoding/json"
)

//go:embed x6-capabilities.json
var x6Capabilities []byte

func x6Description() (obj, obj) {
	var definitions []map[string]any
	if err := json.Unmarshal(x6Capabilities, &definitions); err != nil {
		panic("invalid X6 capabilities")
	}
	commands := obj{}
	for _, definition := range definitions {
		schema := definition["parameters"].(map[string]any)
		requiredNames := map[string]bool{}
		if names, ok := schema["required"].([]any); ok {
			for _, name := range names {
				requiredNames[name.(string)] = true
			}
		}
		required, optional := obj{}, obj{}
		for name, value := range schema["properties"].(map[string]any) {
			if requiredNames[name] {
				required[name] = value
			} else {
				optional[name] = value
			}
		}
		commands[definition["name"].(string)] = obj{"description": definition["description"], "required": required, "optional": optional}
	}
	return commands, obj{"platform": obj{"about": "Android API 19 household display application.", "commands": []any{}, "events": []any{}}, "device": obj{"about": "An Android X6 box with an HDMI screen and audio output, large subtitles, photos, stories, household cards and media playlists.", "commands": definitions, "events": []any{}}}
}
