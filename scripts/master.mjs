// MASTER.md is the source of truth. Only the JSON island in the offline view is generated.
import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

export const batches = ["分批", "同批"];
export const master = new URL("../docs/MASTER.md", import.meta.url);
export const board = new URL("../docs/engineering/ui/plan.html", import.meta.url);

function table(text, header) {
  const rows = text.split("\n");
  const index = rows.findIndex((line) => line.startsWith("| " + header + " |"));
  assert.ok(index >= 0, "Missing table " + header);
  const values = [];
  for (let i = index + 2; rows[i]?.startsWith("|"); i++) {
    values.push(cells(rows[i]));
  }
  return values;
}

const cells = (s) => s.split("|").slice(1, -1).map((item) => item.trim());

function deps(text) {
  if (text === "—") return [];
  assert.match(text, /^T\d{2}(、T\d{2})*$/, "Invalid prerequisite list " + text);
  return text.split("、");
}

// Expand both "T01～T04" and "ORDER-01～04". Do not mistake a suffix in an ID for a case.
export function expand(text) {
  const result = [];
  for (const [, prefix, from, repeated, to] of text.matchAll(
    /(?<![A-Za-z0-9-])([A-Z]+-|[TPLVWFSX])(\d{2})(?:～([A-Z]+-|[TPLVWFSX])?(\d{2}))?(?!\d)/g,
  )) {
    assert.ok(!repeated || repeated === prefix, "Mixed prefixes in " + text);
    const end = Number(to ?? from);
    assert.ok(Number(from) <= end, "Reversed range in " + text);
    for (let i = Number(from); i <= end; i++) result.push(prefix + String(i).padStart(2, "0"));
  }
  return result;
}

export function parseMaster(text) {
  const stages = new Map();
  for (const [stage, list] of table(text, "阶段 | 本阶段新增任务")) {
    const keys = expand(list);
    assert.equal(keys.length, Number(list.match(/共 (\d+) 项/)?.[1]), stage);
    for (const id of keys) {
      assert.ok(!stages.has(id), "Repeated stage assignment " + id);
      stages.set(id, stage);
    }
  }
  const tasks = new Map();
  const work = text.split("## 3. 首发工作包")[1]?.split("## 5. 工量")[0];
  assert.ok(work, "Missing MASTER work packages");
  for (const line of work.split("\n")) {
    if (!/^\| T\d+ /.test(line)) continue;
    const parts = cells(line);
    const [label, owner, required, deliverable, refs, evidence] = parts;
    const [id, ...name] = label.split(" · ")[0].split(" ");
    assert.equal(parts.length, 6, "Expected six fields " + id);
    assert.ok(parts.every(Boolean) && name.length, "Missing task field " + id);
    assert.ok(!tasks.has(id), "Duplicate task " + id);
    const [left, right] = owner.split(" · ");
    const estimated = /^[ABF]/.test(left);
    const lead = estimated ? left : right;
    assert.match(lead, /^[ABF](\+[ABF])*$/);
    const stage = estimated ? stages.get(id) ?? label.split(" · ")[1] : left;
    assert.match(stage ?? "", /^(G[0-5]|后续|分批)$/, "Missing stage " + id);
    if (estimated) assert.match(right, /^\d+(?:\.\d+)?(?:～\d+(?:\.\d+)?)?$/);
    tasks.set(id, {
      id, name: name.join(" "), lead, stage, effort: estimated ? right : null,
      required: deps(required), deliverable, refs, evidence, early: [], preview: "",
      extra: { 分批: [], 同批: [] },
    });
  }
  const expected = Array.from({ length: 67 }, (_, i) => "T" + String(i + 1).padStart(2, "0"));
  assert.deepEqual([...tasks.keys()].sort(), expected, "Task IDs differ from the approved plan");
  for (const [id, required, preview] of table(text, "编号 | 先行前置")) {
    const task = tasks.get(id);
    assert.ok(task && !task.preview && preview && required !== "—", "Invalid early start " + id);
    task.early = deps(required);
    task.preview = preview;
  }
  const branchIds = new Set();
  for (const [id, later, together] of table(text, "受影响任务 | 分批追加")) {
    assert.ok(tasks.has(id) && !branchIds.has(id), "Invalid branch " + id);
    branchIds.add(id);
    tasks.get(id).extra = { 分批: deps(later), 同批: deps(together) };
  }
  return [...tasks.values()].sort((a, b) => a.id.localeCompare(b.id));
}

export function graph(tasks, batch) {
  assert.ok(batches.includes(batch), "A2 requires an explicit batch");
  const nodes = new Map(tasks.map((t) => [t.id, {
    ...t,
    stage: t.stage === "分批" ? (batch === "同批" ? "G2" : "G4") : t.stage,
    needs: [...t.required, ...t.extra[batch]],
    children: [], upstream: new Set(),
  }]));
  function visit(id, stack = []) {
    const node = nodes.get(id);
    const path = [...stack, id];
    assert.ok(node, "Unknown prerequisite " + path.join(" → "));
    if (node.level) return node;
    assert.ok(!stack.includes(id), "Cycle " + path.join(" → "));
    assert.equal(new Set(node.needs).size, node.needs.length, "Duplicate edge " + id);
    let level = 1;
    for (const parentId of node.needs) {
      const parent = visit(parentId, path);
      parent.children.push(id);
      node.upstream.add(parentId);
      for (const key of parent.upstream) node.upstream.add(key);
      level = Math.max(level, parent.level + 1);
    }
    node.level = level;
    assert.equal(new Set(node.early).size, node.early.length, "Duplicate early edge " + id);
    for (const key of node.early) {
      assert.ok(node.upstream.has(key), "Invalid early dependency " + id + " → " + key);
    }
    if (node.early.length) {
      const before = new Set(node.early.flatMap((p) => [p, ...nodes.get(p).upstream]));
      assert.ok(before.size < node.upstream.size, "No advance work possible for " + id);
    }
    return node;
  }
  for (const id of nodes.keys()) visit(id);
  for (const node of nodes.values()) node.children.sort();
  return nodes;
}

export function inputIds(text) {
  const inputs = [];
  for (const [, type, low, high] of text.matchAll(/\b([ABCD])(\d+)(?:～\1?(\d+))?/g)) {
    assert.ok(+low <= +(high ?? low), "Reversed input range " + text);
    for (let n = +low; n <= +(high ?? low); n++) inputs.push(type + n);
  }
  return inputs;
}

// Child gates are part of a T delivery. Keeping them separate avoids adding
// the whole cost of an existing feature to each parent's original estimate.
export function operationsPlan(source, tasks) {
  const graphByBatch = batches.map((batch) => graph(tasks, batch));
  const items = new Map();
  for (const fields of table(source, "后台任务 | 归属")) {
    const [id, parent, needs, owner, days, name, refs, evidence, state] = fields;
    assert.ok(fields.length === 9 && fields.every(Boolean), "Missing BG field");
    assert.equal(id, "BG" + String(items.size + 1).padStart(2, "0"), "Out-of-order BG task");
    assert.match(state, /^(待实施|开发中|待复核|已复核|受阻)$/);
    assert.match(owner, /^[ABF](\+[ABF])*$/);
    const upstream = needs === "—" ? [] : needs.split("、");
    assert.equal(new Set(upstream).size, upstream.length, "Duplicate BG dependency");
    const stage = graphByBatch[0].get(parent)?.stage;
    assert.ok(["G2", "G4", "G5"].includes(stage), "Invalid parent " + parent);
    const limits = days.split("～").map(Number);
    assert.ok(stage === "G2" ? limits.length === 2 && limits[0] > 0 && limits[1] >= limits[0]
      : days === "另估", "Invalid BG budget " + id);
    const ancestors = new Set(upstream);
    for (const key of upstream) {
      const prior = items.get(key);
      assert.ok(prior, "Unknown BG dependency or cycle " + key);
      assert.ok(prior.parent === parent || graphByBatch.every(g => g.get(parent).upstream.has(prior.parent)),
        "Incompatible BG dependency " + key + " → " + id);
      for (const code of prior.ancestors) ancestors.add(code);
    }
    const keys = refs.split("、").flatMap(ref => {
      const m = ref.match(/^([A-Z]+-|OB)(\d\d)(?:～(\d\d))?$/);
      assert.ok(m && Number(m[2]) <= Number(m[3] ?? m[2]), "Invalid BG scope " + ref);
      return Array.from({ length: Number(m[3] ?? m[2]) - Number(m[2]) + 1 },
        (_, n) => m[1] + String(Number(m[2]) + n).padStart(2, "0"));
    });
    items.set(id, {id, parent, stage, needs: upstream, owner, days, name, refs, evidence, state, keys, ancestors});
  }
  assert.equal(items.size, 21);
  assert.equal(items.get("BG15").ancestors.size, 14, "BG15 must cover all first-release modules");
  return [...items.values()].map(({ancestors, ...item}) => item);
}

export function planData(source) {
  const tasks = parseMaster(source);
  const children = operationsPlan(source, tasks);
  const graphs = batches.map((b) => graph(tasks, b));
  return tasks.map(({ id, name, lead, effort, deliverable, refs, evidence, early, preview }) => {
    const scenarios = graphs.map((nodes) => {
      const { stage, needs, level } = nodes.get(id);
      return { stage, needs, level };
    });
    const operations = children.filter(t => t.parent === id);
    return { id, name, lead, effort, deliverable, refs, keys: [...expand(refs), ...inputIds(refs)], evidence, early, preview, scenarios,
      ...(operations.length ? { operations } : {}) };
  });
}

export function withPlan(html, data) {
  const start = '<script id="plan-data" type="application/json">';
  const i = html.indexOf(start);
  const j = html.indexOf("</script>", i);
  assert.ok(i >= 0 && j > i && html.lastIndexOf(start) === i, "Missing or duplicate plan data");
  const lines = data.map((t) => JSON.stringify(t).replaceAll("<", "\\u003c"));
  return html.slice(0, i + start.length) + "\n[\n" + lines.join(",\n") + "\n]\n" + html.slice(j);
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const tasks = planData(readFileSync(master, "utf8"));
  const html = readFileSync(board, "utf8");
  const output = withPlan(html, tasks);
  if (process.argv[2] === "--update" && output !== html) writeFileSync(board, output);
  else assert.ok(html === output, "Refresh the view with node scripts/master.mjs --update");
  for (const [i, batch] of batches.entries()) {
    const release = tasks.filter((t) => /^G[0-3]$/.test(t.scenarios[i].stage));
    console.log(batch, "首发任务", release.length, "先行任务", release.filter((t) => t.preview).length);
  }
}
