import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { engines, packageManager } = JSON.parse(readFileSync("package.json", "utf8"));
assert.equal(process.versions.node, engines.node, "Node.js 版本与锁版不符");
assert.equal(packageManager, `pnpm@${engines.pnpm}`);
assert.equal(
  process.env.npm_config_user_agent?.split(" ")[0],
  `pnpm/${engines.pnpm}`,
  "请用锁定的 pnpm 执行检查",
);
