// docs/engineering/09 is the source of truth for the OC/OW plan. This only reads and reconciles it.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

export const document = new URL("../docs/engineering/09-Octoport任务拆解与里程碑.md", import.meta.url);

const seq = (from, to) => Array.from({ length: to - from + 1 }, (_, i) => from + i);
const pad = (n) => String(n).padStart(2, "0");
const split = { 2: 2, 15: 2, 23: 3 };
// Canonical order; "OC01～OC22" means the contiguous slice of this list.
export const taskIds = seq(1, 24).flatMap((n) =>
  split[n] ? seq(1, split[n]).map((sub) => "OC" + pad(n) + "." + sub) : ["OC" + pad(n)]);
export const caseIds = seq(1, 22).map((n) => "OW" + pad(n));
export const milestoneIds = seq(0, 5).map((n) => "M" + n);
const base = milestoneIds.slice(0, 5);
const externalIds = new Set([
  ...seq(1, 6).map((n) => "P" + n), ...seq(1, 67).map((n) => "T" + pad(n)),
  ...seq(1, 4).map((n) => "C" + n), ...seq(1, 5).map((n) => "D" + n),
]);

const plain = (text) => text.replaceAll("`", "").replaceAll("**", "").trim();
const cells = (line) => line.split("|").slice(1, -1).map((item) => item.trim());

function section(text, from, to) {
  const i = text.indexOf("\n" + from);
  const j = text.indexOf("\n" + to, i + 1);
  assert.ok(i >= 0 && j > i, "Missing section " + from);
  return text.slice(i, j);
}

function table(text, header) {
  const lines = text.split("\n");
  const index = lines.findIndex((line) => line.startsWith("| " + header[0] + " |"));
  assert.ok(index >= 0, "Missing table " + header[0]);
  assert.deepEqual(cells(lines[index]), header, "Unexpected columns in table " + header[0]);
  const rows = [];
  for (let i = index + 2; lines[i]?.startsWith("|"); i++) {
    const row = cells(lines[i]);
    assert.equal(row.length, header.length, "Expected " + header.length + " fields: " + lines[i]);
    rows.push(row);
  }
  return rows;
}

// Days are kept as integer half-days, so every total is compared exactly.
function halfDays(text) {
  assert.match(text, /^\d+(\.[05])?$/, "Invalid person-days " + text);
  return Number(text) * 2;
}

function range(text) {
  const match = plain(text).match(/^([\d.]+)～([\d.]+)$/);
  assert.ok(match, "Invalid person-day range " + text);
  const result = [halfDays(match[1]), halfDays(match[2])];
  assert.ok(result[0] > 0 && result[0] <= result[1], "Invalid person-day range " + text);
  return result;
}

// "OC04、OC05", "OC23.1～OC23.3", "P4～P6", "T42/C3/D1～D5".
export function references(text) {
  const value = plain(text);
  if (value === "—") return [];
  return value.split(/[、/]/).flatMap((token) => {
    const ends = token.trim().split("～");
    assert.ok(ends.length <= 2 && ends.every(Boolean), "Invalid reference " + token);
    if (ends.length === 1) return ends;
    const [from, to] = ends;
    if (from.startsWith("OC")) {
      const i = taskIds.indexOf(from);
      const j = taskIds.indexOf(to);
      assert.ok(i >= 0 && j >= i, "Invalid task range " + token);
      return taskIds.slice(i, j + 1);
    }
    const [, prefix, low] = from.match(/^([PCD])(\d)$/) ?? [];
    const [, repeated, high] = to.match(/^([PCD])?(\d)$/) ?? [];
    assert.ok(prefix && high && (!repeated || repeated === prefix) && +low <= +high, "Invalid range " + token);
    return seq(+low, +high).map((n) => prefix + n);
  });
}

export function caseReferences(text) {
  return [...plain(text).matchAll(/OW(\d+)(?:～OW(\d+))?/g)].flatMap(([token, low, high = low]) => {
    assert.ok(low.length === 2 && high.length === 2 && +low <= +high, "Invalid OW reference " + token);
    return seq(+low, +high).map((n) => "OW" + pad(n));
  });
}

function parseMermaid(text) {
  const block = text.match(/```mermaid\n([\s\S]*?)```/)?.[1];
  assert.ok(block, "Missing mermaid graph");
  const names = new Map();
  const nodes = [];
  const links = [];
  let group = null;
  for (const line of block.split("\n").map((s) => s.trim()).filter(Boolean)) {
    let match;
    if (line === "flowchart LR") continue;
    if ((match = line.match(/^subgraph (M\d)\[".*"\]$/))) group = match[1];
    else if (line === "end") group = null;
    else if ((match = line.match(/^(OC\d+)\["(OC[\d.]+) [^"]*"\]$/))) {
      assert.ok(group && !names.has(match[1]), "Invalid mermaid node " + line);
      names.set(match[1], match[2]);
      nodes.push({ id: match[2], milestone: group });
    } else {
      match = line.match(/^(OC\d+(?: & OC\d+)*) --> (OC\d+(?: & OC\d+)*)$/);
      assert.ok(match, "Unrecognized mermaid line " + line);
      links.push([match[1].split(" & "), match[2].split(" & ")]);
    }
  }
  const resolve = (key) => {
    assert.ok(names.has(key), "Undeclared mermaid node " + key);
    return names.get(key);
  };
  const edges = links.flatMap(([from, to]) => from.flatMap((a) => to.map((b) => resolve(a) + " → " + resolve(b))));
  return { nodes, edges };
}

export function parseOctoport(text) {
  const preamble = text.slice(0, text.indexOf("\n## 1."));
  const milestones = table(section(text, "### 1.2", "## 2."),
    ["里程碑", "名称", "包含任务（全在当前及上游阶段闭环）", "基础人日", "退出关口与可独立演示成果", "外部依赖"])
    .map(([id, name, list, days]) => ({ id: plain(id), name, tasks: references(list), days: range(days) }));
  const graphText = section(text, "## 2.", "## 3.");
  const work = section(text, "## 3.", "## 4.");
  const headings = [];
  const tasks = [];
  for (const part of work.split("\n### ").slice(1)) {
    const heading = part.split("\n")[0].match(/^3\.\d (M\d) · .+（`([^`]+)` 人日）$/);
    assert.ok(heading, "Invalid milestone heading " + part.split("\n")[0]);
    const [, milestone, days] = heading;
    headings.push({ id: milestone, days: range(days) });
    const rows = table(part, ["编号", "任务名", "主责 · 人日", "前置", "交付内容", "验收与必备反例"]);
    for (const [id, name, owner, required, deliverable, evidence] of rows) {
      const key = plain(id);
      const match = plain(owner).match(/^([ABF](?:\+[ABF])*) · (.+)$/);
      assert.ok(match && new Set(match[1].split("+")).size === match[1].split("+").length, "Invalid owner " + key);
      assert.ok([name, deliverable, evidence].every(Boolean), "Missing task field " + key);
      const refs = references(required);
      tasks.push({
        id: key, name: plain(name), milestone, lead: match[1], effort: range(match[2]),
        prerequisiteText: plain(required), refs,
        needs: refs.filter((ref) => ref.startsWith("OC")),
        external: refs.filter((ref) => !ref.startsWith("OC")),
        cases: caseReferences(evidence),
      });
    }
  }
  const summaryText = section(text, "## 4.", "## 5.");
  const summary = table(summaryText, ["维度", "覆盖范围", "估计人日", "折合人周（5 人日/周）", "核算校验说明"])
    .map(([label, scope, days, weeks, note]) => ({
      label: plain(label), scope: plain(scope), days: range(days), weeks: plain(weeks), note: plain(note),
    }));
  const acceptance = table(text.slice(text.indexOf("\n## 5.")), ["编号", "归属任务", "核心验收路径与必补高危反例"])
    .map(([id, owners, description]) => ({ id: plain(id), owners: references(owners), description: plain(description) }));
  // Indented, emphasised or detached rows end a Markdown table early or escape it; count them all.
  // The leading pipe is optional in GFM, so a row without it is counted as well.
  const planRow = /^[\s>]*(?:\|[\s*`_~[]*O[CW]\d|[*`_~[]*O[CW]\d+(?:\.\d+)?(?:\]\([^)]*\))?[\s*`_~\]]*\|)/;
  const listed = (part) => part.split("\n").filter((line) => planRow.test(line)).length;
  assert.equal(listed(work), tasks.length, "Task row outside the parsed tables");
  assert.equal(listed(text.slice(text.indexOf("\n## 5."))), acceptance.length, "OW row outside the parsed table");
  return { preamble: plain(preamble), milestones, mermaid: parseMermaid(graphText), headings, tasks, summary, acceptance };
}

const sameSet = (actual, expected, message) => {
  assert.equal(new Set(actual).size, actual.length, "Duplicate entry: " + message);
  assert.deepEqual([...actual].sort(), [...expected].sort(), message);
};

export function validate(plan) {
  const { milestones, mermaid, headings, tasks, summary, acceptance } = plan;
  const nodes = new Map();
  for (const task of tasks) {
    assert.ok(!nodes.has(task.id), "Duplicate task " + task.id);
    nodes.set(task.id, task);
  }
  assert.equal(tasks.length, 28, "Expected 28 slices");
  sameSet([...nodes.keys()], taskIds, "Task IDs differ from the approved plan");
  for (const task of tasks) {
    assert.equal(new Set(task.refs).size, task.refs.length, "Duplicate prerequisite " + task.id);
    for (const ref of task.needs) assert.ok(nodes.has(ref), "Unknown prerequisite " + ref + " → " + task.id);
    for (const ref of task.external) assert.ok(externalIds.has(ref), "Unknown prerequisite " + ref + " → " + task.id);
  }
  const done = new Set();
  const visit = (id, stack) => {
    if (done.has(id)) return;
    assert.ok(!stack.includes(id), "Cycle " + [...stack, id].join(" → "));
    for (const parent of nodes.get(id).needs) visit(parent, [...stack, id]);
    done.add(id);
  };
  for (const id of nodes.keys()) visit(id, []);
  for (const task of tasks) {
    for (const parent of task.needs) {
      assert.ok(nodes.get(parent).milestone <= task.milestone,
        "Milestone inversion " + parent + " (" + nodes.get(parent).milestone + ") → " + task.id + " (" + task.milestone + ")");
    }
  }

  sameSet(mermaid.nodes.map((n) => n.id), taskIds, "Mermaid nodes differ from the task tables");
  for (const node of mermaid.nodes) {
    assert.equal(node.milestone, nodes.get(node.id).milestone, "Mermaid milestone differs for " + node.id);
  }
  sameSet(mermaid.edges, tasks.flatMap((t) => t.needs.map((p) => p + " → " + t.id)),
    "Mermaid edges differ from the prerequisite column");

  assert.deepEqual(milestones.map((m) => m.id), milestoneIds, "Milestone table rows");
  assert.deepEqual(headings.map((m) => m.id), milestoneIds, "Milestone headings");
  const total = (group) => [0, 1].map((i) => group.reduce((sum, t) => sum + t.effort[i], 0));
  const inside = (ids) => tasks.filter((t) => ids.includes(t.milestone));
  for (const [i, id] of milestoneIds.entries()) {
    const group = inside([id]);
    sameSet(milestones[i].tasks, group.map((t) => t.id), "Milestone task list " + id);
    assert.deepEqual(milestones[i].days, total(group), "Milestone subtotal " + id);
    assert.deepEqual(headings[i].days, total(group), "Heading subtotal " + id);
  }

  const labels = [
    "M0～M4 基础研发", "├ 其中首位主责 A", "├ 其中首位主责 B", "└ 其中首位主责 F", "Q-OC 额外质量专项",
    "M0～M4 合计（本地全闭环）", "M5 真实厂商与放行", "融合增量总计",
  ];
  assert.deepEqual(summary.map((row) => row.label), labels, "Summary rows");
  const [core, a, b, f, quality, local, release, all] = summary;
  const add = (x, y) => [x[0] + y[0], x[1] + y[1]];
  const coreTasks = inside(base);
  const releaseTasks = inside(["M5"]);
  assert.deepEqual(core.days, total(coreTasks), "Summary M0～M4 base");
  const leads = [a, b, f].map((row, i) => {
    const role = "ABF"[i];
    const group = coreTasks.filter((t) => t.lead.startsWith(role));
    assert.deepEqual(row.days, total(group), "Summary lead " + role);
    assert.equal(Number(row.scope.match(/^(\d+) 个切片/)?.[1]), group.length, "Summary lead count " + role);
    return row.days;
  });
  assert.deepEqual(local.days, add(core.days, quality.days), "Summary M0～M4 total");
  assert.deepEqual(release.days, total(releaseTasks), "Summary M5");
  assert.deepEqual(all.days, add(local.days, release.days), "Summary grand total");
  // weeks = days / 5 = half-days / 10, which is exact with one decimal place.
  const tenths = (n) => (n / 10).toFixed(1);
  for (const row of summary) assert.equal(row.weeks, row.days.map(tenths).join("～"), "Summary weeks " + row.label);
  const covered = (scope) => references(scope.split("（")[0].replaceAll(" + ", "、"));
  sameSet(covered(core.scope), coreTasks.map((t) => t.id), "Summary M0～M4 scope");
  assert.equal(Number(core.scope.match(/（(\d+) 个切片）/)?.[1]), coreTasks.length, "Summary M0～M4 count");
  sameSet(covered(release.scope), releaseTasks.map((t) => t.id), "Summary M5 scope");

  const show = ([low, high]) => low / 2 + "～" + high / 2;
  assert.equal(core.note, base.map((id, i) => id + "(" + show(milestones[i].days) + ")").join(" + ") +
    " = " + show(core.days), "Summary formula M0～M4");
  for (const [i, row] of [b, f].entries()) {
    const terms = leads.map((days) => (days[i] / 2).toFixed(1)).join(" + ");
    assert.equal(row.note, terms + " = " + (core.days[i] / 2).toFixed(1), "Summary lead formula");
  }
  const quoted = quality.scope.match(/OC22 的 ([\d.～]+) 人日/)?.[1];
  assert.equal(quoted, show(nodes.get("OC22").effort), "Summary OC22 deduction");
  for (const phrase of [
    "共拆分 28 个可执行切片", "22 组验收用例", "6 个里程碑",
    "基础 " + show(core.days) + " 人日 + 额外质量专项 " + show(quality.days) + " 人日",
  ]) assert.ok(plan.preamble.includes(phrase), "Preamble differs: " + phrase);

  assert.equal(acceptance.length, 22, "Expected 22 OW groups");
  sameSet(acceptance.map((c) => c.id), caseIds, "OW IDs differ from the approved plan");
  for (const item of acceptance) {
    assert.ok(item.owners.length && item.description, "OW without owner or description " + item.id);
    assert.equal(new Set(item.owners).size, item.owners.length, "Duplicate OW owner " + item.id);
    for (const id of item.owners) assert.ok(nodes.has(id), "Unknown OW owner " + id + " in " + item.id);
  }
  for (const task of tasks) {
    for (const id of task.cases) assert.ok(caseIds.includes(id), "Unknown OW " + id + " in " + task.id);
  }
  // §5 decides ownership; extra references in §3 only mean related acceptance.
  for (const item of acceptance) {
    for (const id of item.owners) {
      assert.ok(nodes.get(id).cases.includes(item.id), "OW owner " + id + " does not reference " + item.id);
    }
  }
  return plan;
}

export function exportData({ tasks, acceptance }) {
  return {
    tasks: tasks.map(({ id, name, milestone, lead, effort, prerequisiteText, needs, external }) =>
      ({ id, name, milestone, lead, days: effort.map((n) => n / 2), prerequisiteText, needs, external })),
    acceptance,
  };
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const plan = validate(parseOctoport(readFileSync(document, "utf8")));
  if (process.argv[2] === "--json") console.log(JSON.stringify(exportData(plan)));
  else console.log("通过　" + plan.tasks.length + " 个切片、" + plan.acceptance.length + " 组 OW 验收，依赖与工量一致。");
}
