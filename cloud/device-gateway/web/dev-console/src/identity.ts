export interface DevConsoleIdentity {
  device_id: string;
  product_id: string;
  agent_id: string;
}

export interface IdentityStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export const DEV_CONSOLE_IDENTITY_STORAGE_KEY = "device-gateway.dev-console.identity.v1";
export const DEV_CONSOLE_IDENTITY_PATTERN = /^[A-Za-z0-9._:-]{1,128}$/;

const identityFields = ["device_id", "product_id", "agent_id"] as const;

export function normalizeDevConsoleIdentity(identity: DevConsoleIdentity): DevConsoleIdentity {
  return {
    device_id: String(identity.device_id || "").trim(),
    product_id: String(identity.product_id || "").trim(),
    agent_id: String(identity.agent_id || "").trim()
  };
}

export function invalidDevConsoleIdentityField(identity: DevConsoleIdentity): keyof DevConsoleIdentity | null {
  const normalized = normalizeDevConsoleIdentity(identity);
  return identityFields.find((field) => !DEV_CONSOLE_IDENTITY_PATTERN.test(normalized[field])) || null;
}

export function devConsoleIdentityFieldLabel(field: keyof DevConsoleIdentity): string {
  return {
    device_id: "Device ID",
    product_id: "Product ID",
    agent_id: "Agent ID"
  }[field];
}

export function devConsoleIdentityEquals(left: DevConsoleIdentity, right: DevConsoleIdentity): boolean {
  const normalizedLeft = normalizeDevConsoleIdentity(left);
  const normalizedRight = normalizeDevConsoleIdentity(right);
  return identityFields.every((field) => normalizedLeft[field] === normalizedRight[field]);
}

export function loadDevConsoleIdentity(
  storage: IdentityStorage | null | undefined,
  fallback: DevConsoleIdentity
): DevConsoleIdentity {
  const normalizedFallback = normalizeDevConsoleIdentity(fallback);
  if (!storage) return normalizedFallback;
  try {
    const stored = storage.getItem(DEV_CONSOLE_IDENTITY_STORAGE_KEY);
    if (!stored) return normalizedFallback;
    const parsed = JSON.parse(stored) as Partial<DevConsoleIdentity> | null;
    if (!parsed || typeof parsed !== "object") return normalizedFallback;
    const candidate = normalizeDevConsoleIdentity({
      device_id: typeof parsed.device_id === "string" ? parsed.device_id : "",
      product_id: typeof parsed.product_id === "string" ? parsed.product_id : "",
      agent_id: typeof parsed.agent_id === "string" ? parsed.agent_id : ""
    });
    return invalidDevConsoleIdentityField(candidate) ? normalizedFallback : candidate;
  } catch {
    return normalizedFallback;
  }
}

// A creative-page deep link may select a newly published device. Only the
// device ID travels in the URL; product and Agent stay with the console's
// stored/default identity.
export function applyDeviceIDQueryParam(identity: DevConsoleIdentity, search: string): DevConsoleIdentity {
  const normalizedIdentity = normalizeDevConsoleIdentity(identity);
  const deviceID = new URLSearchParams(search).get("device_id");
  if (!deviceID) return normalizedIdentity;
  const candidate = normalizeDevConsoleIdentity({ ...normalizedIdentity, device_id: deviceID });
  return invalidDevConsoleIdentityField(candidate) ? normalizedIdentity : candidate;
}

export function saveDevConsoleIdentity(
  storage: IdentityStorage | null | undefined,
  identity: DevConsoleIdentity
): boolean {
  const normalized = normalizeDevConsoleIdentity(identity);
  if (!storage || invalidDevConsoleIdentityField(normalized)) return false;
  try {
    storage.setItem(DEV_CONSOLE_IDENTITY_STORAGE_KEY, JSON.stringify(normalized));
    return true;
  } catch {
    return false;
  }
}
