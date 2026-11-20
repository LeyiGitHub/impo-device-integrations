import assert from "node:assert/strict";
import test from "node:test";

import {
	applyDeviceIDQueryParam,
  DEV_CONSOLE_IDENTITY_STORAGE_KEY,
  devConsoleIdentityEquals,
  invalidDevConsoleIdentityField,
  loadDevConsoleIdentity,
  normalizeDevConsoleIdentity,
  saveDevConsoleIdentity
} from "../src/identity.ts";

const fallback = {
  device_id: "device-001",
  product_id: "browser-device",
  agent_id: "phoneclaw"
};

function memoryStorage(initial = null) {
  let value = initial;
  return {
    getItem(key) {
      assert.equal(key, DEV_CONSOLE_IDENTITY_STORAGE_KEY);
      return value;
    },
    setItem(key, next) {
      assert.equal(key, DEV_CONSOLE_IDENTITY_STORAGE_KEY);
      value = next;
    },
    value() {
      return value;
    }
  };
}

test("identity values are trimmed and compared after normalization", () => {
  const normalized = normalizeDevConsoleIdentity({
    device_id: " device.alice ",
    product_id: " browser-device ",
    agent_id: " phoneclaw:news "
  });

  assert.deepEqual(normalized, {
    device_id: "device.alice",
    product_id: "browser-device",
    agent_id: "phoneclaw:news"
  });
  assert.equal(devConsoleIdentityEquals(normalized, {
    device_id: " device.alice",
    product_id: "browser-device ",
    agent_id: "phoneclaw:news"
  }), true);
});

test("identity validation accepts protocol-safe IDs up to 128 bytes", () => {
  assert.equal(invalidDevConsoleIdentityField(fallback), null);
  assert.equal(invalidDevConsoleIdentityField({ ...fallback, device_id: "" }), "device_id");
  assert.equal(invalidDevConsoleIdentityField({ ...fallback, product_id: "has space" }), "product_id");
  assert.equal(invalidDevConsoleIdentityField({ ...fallback, agent_id: "a".repeat(129) }), "agent_id");
  assert.equal(invalidDevConsoleIdentityField({
    device_id: "a_b.c:d-1",
    product_id: "p".repeat(128),
    agent_id: "agent_1"
  }), null);
});

test("stored identity overrides defaults only when the complete value is valid", () => {
  const stored = memoryStorage(JSON.stringify({
    device_id: " device-bob ",
    product_id: "browser-device-2",
    agent_id: "phoneclaw"
  }));
  assert.deepEqual(loadDevConsoleIdentity(stored, fallback), {
    device_id: "device-bob",
    product_id: "browser-device-2",
    agent_id: "phoneclaw"
  });

  assert.deepEqual(loadDevConsoleIdentity(memoryStorage("{broken"), fallback), fallback);
  assert.deepEqual(loadDevConsoleIdentity(memoryStorage(JSON.stringify({
    device_id: "device-bob",
    product_id: "bad product",
    agent_id: "phoneclaw"
  })), fallback), fallback);
});

test("creative deep link overrides only a valid device ID", () => {
  assert.deepEqual(applyDeviceIDQueryParam({
    device_id: "stored-device",
    product_id: "browser-device",
    agent_id: "phoneclaw"
  }, "?device_id=device-from-itoy"), {
    device_id: "device-from-itoy",
    product_id: "browser-device",
    agent_id: "phoneclaw"
  });
  assert.deepEqual(applyDeviceIDQueryParam(fallback, "?device_id=bad%2Fdevice"), fallback);
});

test("saving identity persists only a normalized valid value and tolerates storage failures", () => {
  const storage = memoryStorage();
  assert.equal(saveDevConsoleIdentity(storage, {
    device_id: " device-carol ",
    product_id: " browser-device ",
    agent_id: " phoneclaw "
  }), true);
  assert.deepEqual(JSON.parse(storage.value()), {
    device_id: "device-carol",
    product_id: "browser-device",
    agent_id: "phoneclaw"
  });
  assert.equal(saveDevConsoleIdentity(storage, { ...fallback, device_id: "bad/device" }), false);
  assert.equal(saveDevConsoleIdentity({
    getItem: () => null,
    setItem: () => { throw new Error("blocked"); }
  }, fallback), false);
});
