import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { seedCanaries, verifyAssets } from "./credential-check.mjs";

test("正式包和静态资源不得携带服务端凭据或完整环境", () => {
  const dir = mkdtempSync(join(tmpdir(), "lpmm-web-"));
  try {
    const env = {},
      markers = seedCanaries(env);
    assert.equal(new Set(markers).size, 3);
    assert.throws(() => verifyAssets(dir, markers), /缺少/);
    mkdirSync(join(dir, "nested"));
    const target = join(dir, "nested", "asset.js");
    for (const secret of [
      ...Object.values(env),
      Buffer.from(markers[0]).toString("base64"),
      "X-MBX-APIKEY",
      "-----BEGIN PRIVATE KEY-----",
    ]) {
      writeFileSync(target, "a=" + JSON.stringify(secret));
      assert.throws(
        () => verifyAssets(dir, markers),
        (err) => err.message === "浏览器构建发现敏感材料",
      );
    }
    writeFileSync(target, "export const value='报价';");
    verifyAssets(dir, markers);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
