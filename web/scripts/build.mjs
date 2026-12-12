import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { gzipSync } from "node:zlib";
import { build } from "vite";
import { checkBundledModule, inventory } from "./boundaries.mjs";
import { seedCanaries, verifyAssets } from "./credential-check.mjs";
import { verifyProfile } from "./profile.mjs";

const demo = process.argv[2] === "--demo";
assert(process.argv.length === 2 || (demo && process.argv.length === 3), "仅允许显式 --demo 参数");
const plan = inventory();
const markers = seedCanaries(process.env);
mkdirSync("artifacts/build", { recursive: true });
for (const entry of ["platform", "ops"]) {
  const root = `apps/${entry}`;
  const sibling = entry === "ops" ? "platform" : "ops";
  const forbidden = entry === "ops" ? "trading" : "operations";
  const name = demo ? `demo-${entry}` : entry;
  const target = demo ? `artifacts/${name}` : `${root}/dist`;
  const result = await build({
    root,
    configFile: "vite.config.ts",
    mode: demo ? name : "production",
  });
  const members = new Set();
  const assets = {};
  for (const output of result.output) {
    const content = readFileSync(join(target, output.fileName));
    assets[output.fileName] = {
      sha256: createHash("sha256").update(content).digest("hex"),
      gzip: gzipSync(content, { level: 9 }).length,
    };
    if (output.type !== "chunk") continue;
    for (const id of output.moduleIds) {
      const source = relative(".", id);
      assert(
        !source.startsWith(`apps/${sibling}/`) && !source.startsWith(`packages/${forbidden}/`),
        `发布边界错误 ${source}`,
      );
      if (entry === "platform")
        assert(
          !id.includes("/antd/es/table/") && !id.includes("/@rc-component/table/"),
          "交易入口不加载运营表格",
        );
      if (source.startsWith("apps/") || source.startsWith("packages/")) {
        checkBundledModule(plan, root, source);
        members.add(source);
      }
    }
  }
  verifyProfile(members, root, demo);
  verifyAssets(target, markers);
  writeFileSync(
    `artifacts/build/${name}.json`,
    `${JSON.stringify({ sources: [...members].sort(), assets }, null, 2)}\n`,
  );
}
