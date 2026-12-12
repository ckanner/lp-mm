import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { gzipSync } from "node:zlib";
import { build } from "vite";
import { checkBundledModule, inventory } from "./boundaries.mjs";

const plan = inventory();
mkdirSync("artifacts/build", { recursive: true });
for (const entry of ["platform", "ops"]) {
  const root = `apps/${entry}`;
  const sibling = entry === "ops" ? "platform" : "ops";
  const forbidden = entry === "ops" ? "trading" : "operations";
  const result = await build({ root, configFile: "vite.config.ts" });
  const members = new Set();
  const assets = {};
  for (const output of result.output) {
    const content = readFileSync(join(root, "dist", output.fileName));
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
  assert(members.has(`${root}/src/main.tsx`), "入口未打包");
  writeFileSync(
    `artifacts/build/${entry}.json`,
    `${JSON.stringify({ sources: [...members].sort(), assets }, null, 2)}\n`,
  );
}
