import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { copyFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { gzipSync } from "node:zlib";
import { build } from "vite";
import { checkBundledModule, inventory } from "./boundaries.mjs";
import { seedCanaries, verifyAssets } from "./credential-check.mjs";
import { verifyProfile } from "./profile.mjs";

const selected = process.argv[2];
const demo = selected === "--demo";
const apps = ["platform", "ops"];
assert(
  process.argv.length === 2 || (process.argv.length === 3 && (demo || apps.includes(selected))),
  "参数仅支持 platform、ops 或 --demo",
);
const single = apps.includes(selected);
const plan = inventory(single ? `apps/${selected}` : undefined);
const markers = seedCanaries(process.env);
mkdirSync("artifacts/build", { recursive: true });
for (const entry of single ? [selected] : apps) {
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
  if (!demo) {
    // Keep server sources and deployment metadata out of Vite's public root.
    const directory = join("artifacts/sites", entry);
    rmSync(directory, { recursive: true, force: true });
    mkdirSync(join(directory, "assets"), { recursive: true });
    const files = {};
    for (const [file, { sha256 }] of Object.entries(assets)) {
      if (file === ".vite/manifest.json") continue;
      assert(
        file === "index.html" || /^assets\/[\w-]+\.(?:css|js)$/.test(file),
        "未登记的静态文件",
      );
      copyFileSync(join(target, file), join(directory, file));
      files[file] = sha256;
    }
    writeFileSync(join(directory, "site.json"), JSON.stringify({ entry, files }));
    const server = readFileSync("scripts/site-server.mjs", "utf8");
    writeFileSync(
      join(directory, "site.mjs"),
      server + "\nlaunch(process.argv.slice(2), process.env);\n",
    );
    verifyAssets(directory, markers);
  }
  writeFileSync(
    `artifacts/build/${name}.json`,
    `${JSON.stringify({ sources: [...members].sort(), assets }, null, 2)}\n`,
  );
}
