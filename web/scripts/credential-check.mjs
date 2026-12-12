import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

export function seedCanaries(env) {
  // Exercise server-only configuration as well as accidental serialization
  // of Vite's entire public env. Never use an actual signing key in a build.
  return ["LPMM_VENUE_SECRET", "LPMM_TOTP_KEY", "VITE_LPMM_DENY_CANARY"].map((key) => {
    const marker = randomBytes(32).toString("hex");
    env[key] = marker;
    return marker;
  });
}
export function verifyAssets(directory, markers) {
  assert(markers.length > 0);
  const files = readdirSync(directory, { recursive: true, withFileTypes: true });
  assert(
    files.some((f) => f.isFile()),
    "缺少构建产物",
  );
  for (const file of files) {
    if (file.isDirectory()) continue;
    assert(file.isFile(), "禁止构建产物链接");
    const bytes = readFileSync(join(file.parentPath, file.name));
    const sensitive =
      markers.some(
        (value) => bytes.includes(value) || bytes.includes(Buffer.from(value).toString("base64")),
      ) ||
      /-----BEGIN (?:RSA |EC |OPENSSH |ENCRYPTED )?PRIVATE KEY-----|X-MBX-APIKEY|LPMM_VENUE_SECRET|LPMM_TOTP_KEY|VITE_LPMM_DENY_CANARY/i.test(
        bytes.toString("utf8"),
      );
    assert(!sensitive, "浏览器构建发现敏感材料");
  }
}
