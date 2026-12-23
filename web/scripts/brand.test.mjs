import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { built, verifyBrand } from "./brand.mjs";

const old = ["Honest", "Coin"].join("");
const short = ["H", "NC"].join("");

test("构建产物中的旧品牌会被拦下", (t) => {
  const root = mkdtempSync(join(tmpdir(), "brand-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const dist = join(root, "dist");
  mkdirSync(join(dist, "assets"), { recursive: true });
  assert.throws(() => verifyBrand([dist]), /缺少构建产物/);
  assert.throws(() => verifyBrand([join(root, "absent")]), /ENOENT/);
  assert.throws(() => verifyBrand([]));
  writeFileSync(join(dist, "index.html"), `<title>Octoport a${short}x</title>`);
  verifyBrand([dist]);
  for (const [name, content] of [
    ["app.js", `const title = "${old.toUpperCase()}";`],
    ["app.css", `.x::after { content: "${short}"; }`],
    [`${old.toLowerCase()}.svg`, "<svg/>"],
  ]) {
    const file = join(dist, "assets", name);
    writeFileSync(file, content);
    assert.throws(() => verifyBrand([dist]), /旧品牌/, name);
    rmSync(file);
  }
  assert.equal(built.length, 4);
});
