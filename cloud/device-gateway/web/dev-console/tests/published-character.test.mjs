import assert from "node:assert/strict";
import test from "node:test";

import { publishedCharacterFromHandoff } from "../src/published-character.ts";

test("published character handoff restores the 3D appearance before device connection", () => {
  const character = publishedCharacterFromHandoff(
    "?device_id=device-1&character_name=%E5%B0%8F%E4%BC%99%E4%BC%B4&outfit=04-astronaut&color=white"
  );

  assert.equal(character?.device_id, "device-1");
  assert.equal(character?.name, "小伙伴");
  assert.equal(character?.appearance.outfit_id, "04-astronaut");
  assert.equal(character?.appearance.body_color_id, "white");
});

test("incomplete handoff does not replace the default device twin", () => {
  assert.equal(publishedCharacterFromHandoff("?device_id=device-1&outfit=04-astronaut"), null);
  assert.equal(publishedCharacterFromHandoff("?device_id=device-1&color=white"), null);
});
