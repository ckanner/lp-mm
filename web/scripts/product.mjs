import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { parse } from "@babel/parser";

// Each site owns one feature package. Everything else that belongs to another
// site stays out of its bundle, even when a shared package could reach it.
export const features = { platform: "trading", ops: "operations", wallet: "wallet" };
// A path may follow a host, so an absolute URL is no way around the scan.
const wire = {
  platform: /(?<!\/ops|\/wallet)\/v1(?![\w.-])/g,
  ops: /\/ops\/v1(?![\w.-])/g,
  wallet: /\/wallet\/v1(?![\w.-])/g,
};

/** Whether a bundled module belongs to another site. */
export function foreign(entry, source) {
  if (
    Object.entries(features).some(
      ([app, feature]) =>
        app !== entry &&
        (source.startsWith(`apps/${app}/`) || source.startsWith(`packages/${feature}/`)),
    )
  )
    return true;
  const wallet =
    /^packages\/contracts\/(?:src\/(?:wallet|kyc|checksum)\.ts|gen\/wallet_\w+\.ts)$/.test(source);
  if (entry !== "wallet") return wallet;
  // The institution session and trading messages live in shared packages.
  return (
    (source.startsWith("packages/contracts/") && !wallet) ||
    (source.startsWith("packages/session/") && source !== "packages/session/src/reply.ts")
  );
}

function* sources(directory) {
  for (const item of readdirSync(directory, { recursive: true, withFileTypes: true })) {
    if (item.isFile() && /\.tsx?$/.test(item.name))
      yield readFileSync(join(item.parentPath, item.name), "utf8");
  }
}

function* phrases(node) {
  if (!node || typeof node !== "object") return;
  const text =
    { StringLiteral: node.value, JSXText: node.value, TemplateElement: node.value?.cooked }[
      node.type
    ] ?? "";
  // Minifiers rename code but keep what the user reads.
  if (!text.trim().includes("\n") && /\p{Script=Han}{4}/u.test(text)) yield text.trim();
  for (const [key, child] of Object.entries(node)) if (key !== "loc") yield* phrases(child);
}

/** Phrases that only another site's own source contains. */
export function marks(root, entry) {
  const shared = ["session", "ui", "contracts", features[entry]].map((name) => `packages/${name}`);
  const own = [`apps/${entry}`, ...shared]
    .map((unit) => `${unit}/src`)
    .concat("packages/contracts/gen")
    .flatMap((path) => [...sources(join(root, path))])
    .join("\n");
  const found = new Map();
  for (const [app, feature] of Object.entries(features)) {
    // The wallet keeps no phrases in source. Its endpoint prefix covers it.
    if (app === entry || app === "wallet") continue;
    for (const unit of [`apps/${app}`, `packages/${feature}`]) {
      const unique = new Set();
      for (const source of sources(join(root, unit, "src"))) {
        const { program } = parse(source, { sourceType: "module", plugins: ["typescript", "jsx"] });
        for (const text of phrases(program)) if (!own.includes(text)) unique.add(text);
      }
      assert(unique.size > 0, `缺少可识别的源码文字 ${unit}`);
      found.set(unit, unique);
    }
  }
  return found;
}

export function verifyProduct(directory, entry, found) {
  const files = readdirSync(directory, { recursive: true, withFileTypes: true }).filter((file) =>
    file.isFile(),
  );
  const text = files
    .map((file) => readFileSync(join(file.parentPath, file.name), "utf8"))
    .join("\n");
  assert(/<script type="module"/.test(text), `缺少构建产物 ${directory}`);
  for (const [unit, unique] of found) {
    for (const mark of unique)
      assert(!text.includes(mark), `${directory} 混入 ${unit} 「${mark}」`);
  }
  // The institution sites share one session client that names both prefixes as
  // bare literals. Only that form is exempt, and never towards the wallet.
  for (const [app, prefix] of Object.entries(wire)) {
    if (app === entry) continue;
    const shared = app !== "wallet" && entry !== "wallet";
    for (const { 0: path, index } of text.matchAll(prefix)) {
      const around = text[index - 1] + text[index + path.length];
      assert(shared && /^(?:""|''|``)$/.test(around), `${directory} 含其他站点的接口 ${path}`);
    }
  }
}

if (import.meta.main) {
  for (const entry of Object.keys(features)) {
    const found = marks(".", entry);
    for (const directory of [`apps/${entry}/dist`, `artifacts/demo-${entry}`])
      verifyProduct(directory, entry, found);
    // The same scan must refuse a real bundle of every other site.
    for (const other of Object.keys(features).filter((name) => name !== entry))
      assert.throws(
        () => verifyProduct(`apps/${other}/dist`, entry, found),
        /混入|其他站点的接口/,
        `${entry} 的扫描没有识别 ${other} 产物`,
      );
    const count = [...found.values()].reduce((sum, unique) => sum + unique.size, 0);
    console.log("%s 产物不含其他站点代码，比对 %d 条源码文字", entry, count);
  }
}
