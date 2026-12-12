import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { inventory } from "./boundaries.mjs";
import { validate } from "./coverage.mjs";

const root = "artifacts/unit";
rmSync(root, { recursive: true, force: true });
mkdirSync(root, { recursive: true });
const before = inventory();
const write = (name, data) =>
  writeFileSync(`${root}/${name}.json`, `${JSON.stringify(data, null, 2)}\n`);
const read = (name) => JSON.parse(readFileSync(`${root}/${name}.json`, "utf8"));
write("sources", before.hashes);
execFileSync("vitest", ["run", "--config", "vitest.unit.config.ts", "--coverage"], {
  stdio: "inherit",
});
assert.deepEqual(inventory(), before, "单测期间发生源码变化");
const result = validate(
  before,
  read("tests"),
  read("web/coverage-final"),
  read("web/coverage-summary"),
);
write("verified", result);
console.table({ ...result.packages, total: result.total });
