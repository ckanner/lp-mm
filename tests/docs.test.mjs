// Offline checks for the repository's Markdown conventions. No package install required.
import assert from "node:assert/strict";
import { readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, isAbsolute, relative, resolve, sep } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const read = (file) => readFileSync(resolve(root, file), "utf8");
const prototype = "docs/engineering/ui/desk.html";

test("Markdown links resolve inside the checkout with exact case", () => {
  const files = ["README.md", "AGENTS.md"];
  for (const entry of readdirSync(resolve(root, "docs"), { recursive: true })) {
    if (entry.endsWith(".md")) files.push("docs/" + entry);
  }
  const fragments = new Set();
  for (const file of files) {
    const markdown = read(file).replace(/^```[^\n]*\n[\s\S]*?^```\s*$/gm, "");
    for (const [, url] of markdown.matchAll(/\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g)) {
      if (/^(https?:|mailto:|#)/i.test(url)) continue;
      const context = file + " → " + url;
      const [path, hash] = url.split("#");
      const target = decodeURIComponent(path.split("?")[0]);
      assert.ok(!isAbsolute(target) && !/^\w+:/.test(target), context);
      const local = relative(root, resolve(root, dirname(file), target));
      const parts = local.split(sep);
      assert.notEqual(parts[0], "..", context);
      let current = root;
      for (const part of parts) {
        assert.ok(readdirSync(current).includes(part), context);
        current = resolve(current, part);
      }
      assert.ok(statSync(current).isFile(), context);
      if (parts.join("/") === prototype && hash) fragments.add(hash);
    }
  }
  const routes = read(prototype).match(/const\s+navhash\s*=\s*\[([^\]]+)\]/);
  assert.ok(routes, "Missing prototype routes");
  const actual = new Set([...routes[1].matchAll(/['"]([^'"]+)['"]/g)].map((m) => m[1]));
  assert.deepEqual(fragments, actual, "Document every prototype route and remove stale links");
});

test("MASTER has one row per task and no missing or circular prerequisites", () => {
  const tasks = new Map();
  for (const line of read("docs/MASTER.md").split("\n")) {
    const id = line.match(/^\|\s*(T\d+)\s/)?.[1];
    if (!id) continue;
    assert.ok(!tasks.has(id), "Duplicate task " + id);
    const prerequisites = line.split("|")[3].trim();
    assert.match(prerequisites, /^(—|T\d+(?:、T\d+)*)$/, id);
    tasks.set(id, prerequisites === "—" ? [] : prerequisites.split("、"));
  }
  const expected = Array.from({ length: 67 }, (_, i) => "T" + String(i + 1).padStart(2, "0"));
  assert.deepEqual([...tasks.keys()].sort(), expected);
  const done = new Set();
  function visit(id, stack) {
    if (done.has(id)) return;
    const path = [...stack, id];
    assert.ok(tasks.has(id), "Unknown prerequisite " + path.join(" → "));
    assert.ok(!stack.includes(id), "Cycle " + path.join(" → "));
    for (const dependency of tasks.get(id)) visit(dependency, path);
    done.add(id);
  }
  for (const id of tasks.keys()) visit(id, []);
});
