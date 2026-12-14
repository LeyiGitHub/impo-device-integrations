package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestX6CapabilitiesParity(t *testing.T) {
	commands, description := x6Description()
	if len(commands) != 27 {
		t.Fatalf("unexpected command count: %d", len(commands))
	}
	for _, name := range []string{"device.health", "home.update", "gallery.start", "story.load", "media.play", "media.control", "speaker.say", "display.show_text", "display.status", "display.control"} {
		if commands[name] == nil {
			t.Fatal("missing command", name)
		}
	}
	text := commands["display.show_text"].(obj)
	if text["required"].(obj)["text"] == nil {
		t.Fatal("text must be required")
	}
	device := description["device"].(obj)
	if len(device["commands"].([]map[string]any)) != len(commands) {
		t.Fatal("description mismatch")
	}
	raw, err := os.ReadFile("../../../config/oneplus-living-room.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var original struct {
		Commands []struct {
			Name string `json:"name"`
		}
	}
	if err = json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	for _, command := range original.Commands {
		if commands[command.Name] == nil {
			t.Fatal("lost Android display command", command.Name)
		}
	}
}
