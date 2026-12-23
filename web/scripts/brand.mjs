import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

// Spelled in pieces so the tracked file scan does not match this scanner.
// Bundles carry hashes, so the abbreviation only counts as a whole word.
const retired = [
  new RegExp(["honest", "coin"].join(""), "i"),
  new RegExp(`(?<![A-Za-z0-9])${["H", "NC"].join("")}(?![A-Za-z0-9])`),
];
// Every app must have produced both of its bundles; a missing one fails the scan.
export function built(root) {
  return readdirSync(join(root, "apps"), { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .flatMap(({ name }) => [
      join(root, "apps", name, "dist"),
      join(root, "artifacts", `demo-${name}`),
    ]);
}

export function verifyBrand(directories) {
  assert(directories.length > 0);
  for (const directory of directories) {
    const files = readdirSync(directory, { recursive: true, withFileTypes: true }).filter((file) =>
      file.isFile(),
    );
    assert(files.length > 0, `缺少构建产物 ${directory}`);
    for (const file of files) {
      const path = join(file.parentPath, file.name);
      const text = `${file.name}\n${readFileSync(path, "utf8")}`;
      assert(!retired.some((pattern) => pattern.test(text)), `构建产物出现旧品牌 ${path}`);
    }
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  verifyBrand(built("."));
