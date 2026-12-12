import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { batches, board, expand, graph, master, parseMaster, planData, withPlan } from "../scripts/master.mjs";

const read = (name) => readFileSync(new URL(name, master), "utf8");
const source = read(master);
const tasks = parseMaster(source);
const matching = (pattern, doc) => [...doc.matchAll(pattern)].map((m) => m[1]);
const refs = (items) => new Set(items.flatMap((t) => expand(t.refs)));
const select = (nodes, check) => [...nodes.values()].filter(check);
const ids = (rows) => new Set(rows.map((t) => t.id));
const accepted = (map, targets) => new Set(targets.flatMap((t) => [t, ...map.get(t).upstream]));
const sum = (rows, end) => rows.reduce((total, task) => total + Number(task.effort.split("～").at(end)), 0);

test("Every task includes a test, acceptance evidence and a traceable requirement", () => {
  const used = refs(tasks);
  const first = refs(tasks.filter((t) => t.effort && t.stage !== "分批"));
  const docs = read("02-系统技术方案.md").split("### 2.2 ")[1].split("**会议增量**")[0];
  const matrix = docs.split("\n").filter((l) => l.startsWith("| ")).map((line) => line.split("|"));
  const scope = (i) => new Set(matrix.flatMap((row) => expand(row[i])));
  const baseline = scope(3);
  const later = scope(4);
  assert.equal(baseline.size, 135);
  assert.equal(later.size, 13);
  assert.equal(new Set([...baseline, ...later]).size, 148);
  const cases = read("engineering/05-验收用例.md");
  const groups = matching(/^\| ([PLVWFSX]\d\d) \|/gm, cases);
  assert.equal(groups.length, 85);
  assert.equal(new Set(groups).size, 85);
  const decisions = matching(/^\| (M-\d\d) /gm, read("03-会后决策与变更.md"));
  assert.equal(new Set(decisions).size, 9);
  const expected = new Set([...baseline, ...decisions, ...groups]);
  assert.deepEqual(first, expected);
  assert.deepEqual(used, new Set([...expected, ...later]));
  const inputs = new Set(matching(/^\| ([ABCD]\d+) \|/gm, read("01-甲方资料与确认清单.md")));
  const linked = new Set();
  for (const task of tasks) {
    assert.ok(task.evidence.trim().length > 10 && task.evidence !== task.deliverable, task.id);
    assert.ok(expand(task.refs).length, task.id);
    for (const [, type, low, high] of task.refs.matchAll(/\b([ABCD])(\d+)(?:～\1?(\d+))?/g)) {
      for (let n = +low; n <= +(high ?? low); n++) linked.add(type + n);
    }
  }
  assert.equal(inputs.size, 28);
  assert.deepEqual(linked, inputs);
  assert.deepEqual(matching(/^\| (\d+) /gm, cases.split("## 7. ")[1]), Array.from({ length: 10 }, (_, i) => String(i + 1)));
});

test("Published staffing and stage totals match the individual tasks", () => {
  const nodes = graph(tasks, "分批");
  const release = select(nodes, (t) => /^G[0-3]$/.test(t.stage));
  const effort = (group) => [sum(group, 0), sum(group, -1)].join("～");
  const roles = [...source.matchAll(/([ABF]) 主责 (\d+) 项、([\d.～]+) 人日/g)];
  assert.deepEqual(roles.map((m) => m[1]), ["A", "B", "F"]);
  for (const [, role, count, days] of roles) {
    const group = release.filter((t) => t.lead.startsWith(role));
    assert.deepEqual([group.length, effort(group)], [Number(count), days], role);
  }
  const stages = [...source.matchAll(/^\| (G\d) \| T.*?，共 \d+ 项 \| ([\d.～]+) \|/gm)];
  assert.deepEqual(stages.map((m) => m[1]), ["G0", "G1", "G2", "G3"]);
  for (const [, stage, days] of stages) {
    assert.equal(effort(release.filter((t) => t.stage === stage)), days, stage);
  }
  const gates = [...source.matchAll(/^\| (G[0-3])(?: · T\d+)? \| (\d+) \| (\d+) \|/gm)];
  assert.deepEqual(gates.map((m) => m[1]), stages.map((m) => m[1]));
  for (const [i, batch] of batches.entries()) {
    const scenario = graph(tasks, batch);
    for (const row of gates) {
      const included = select(scenario, (n) => /^G[0-3]$/.test(n.stage) && n.stage <= row[1]);
      assert.equal(included.length, Number(row[i + 2]), batch + row[1]);
    }
  }
});

for (const batch of batches) {
  const together = batch === "同批";
  const nodes = graph(tasks, batch);
  const release = select(nodes, (n) => /^G[0-3]$/.test(n.stage));
  test(batch + " · gates cover all and only the tasks in scope", () => {
    assert.deepEqual(ids(select(nodes, (n) => !n.needs.length)), new Set(["T01", "T02"]));
    const gates = [["T06", "T58"], ["T42"], ["T48"], ["T49"]];
    const totals = together ? [7, 41, 57, 58] : [7, 41, 55, 56];
    for (const [i, targets] of gates.entries()) {
      const expected = ids(release.filter((n) => n.stage <= "G" + i));
      assert.equal(expected.size, totals[i]);
      assert.deepEqual(accepted(nodes, targets), expected);
    }
    assert.deepEqual(nodes.get("T47").extra[batch], together ? ["T65"] : []);
    assert.deepEqual(nodes.get("T48").extra[batch], together ? ["T66"] : []);
    assert.deepEqual(nodes.get("T66").extra[batch], together ? ["T47"] : ["T49"]);
    assert.deepEqual(accepted(nodes, [together ? "T49" : "T66"]), ids(tasks.filter((t) => t.effort)));
    for (const [id, node] of nodes) {
      for (const parent of node.needs) {
        assert.ok(nodes.get(parent).level < node.level && nodes.get(parent).children.includes(id), id);
      }
    }
  });

  test(batch + " · independent work stays parallel, acceptance keeps safety prerequisites", () => {
    const parallel = [["T01", "T02"], ["T03", "T58"], ["T04", "T05", "T29"], ["T06", "T26"],
      ["T30", "T31", "T62"], ["T36", "T37"], ["T39", "T40"], ["T46", "T47"], ["T51", "T54"]];
    for (const set of parallel) {
      for (const id of set) {
        for (const other of set) assert.ok(!nodes.get(id).upstream.has(other), id + " → " + other);
      }
    }
    const mustWait = {
      T12: ["T14", "T17", "T59", "T61"], T29: ["T03", "T58"], T30: ["T12", "T27", "T28", "T29"],
      T31: ["T12", "T27", "T28", "T29"], T32: ["T24", "T30", "T31", "T62"],
      T39: ["T19"], T44: ["T20"], T46: ["T20", "T44", "T45"], T64: ["T06", "T08", "T24", "T28"],
    };
    for (const [id, parents] of Object.entries(mustWait)) {
      for (const p of parents) assert.ok(nodes.get(id).upstream.has(p), id + " requires " + p);
    }
    const early = select(nodes, (n) => n.preview);
    assert.equal(early.length, 21);
    const componentStage = accepted(nodes, ["T29"]);
    const pages = early.filter((n) => n.lead.startsWith("F") && n.early.every((p) => componentStage.has(p)) && !componentStage.has(n.id));
    assert.deepEqual(ids(pages), new Set(["T30", "T31", "T32", "T38", "T39", "T40", "T41", "T62", "T63"]));
    for (const n of pages) assert.ok(n.needs.some((p) => !componentStage.has(p)), n.id);
  });

  test(batch + " · scope, estimates, frontend capacity and acceptance counts reconcile", () => {
    const frontend = release.filter((t) => t.lead.startsWith("F"));
    assert.deepEqual([frontend.length, sum(frontend, 0), sum(frontend, -1)], [11, 54, 59]);
    const quality = matching(/^\| Q\d .+? \| .+? \| ([\d～]+) \|/gm, source).map((effort) => ({ effort }));
    assert.equal(quality.length, 6);
    const work = [0, -1].map((n) => sum(release, n) + sum(quality, n));
    assert.deepEqual(work, together ? [300.5, 354.5] : [291.5, 341.5]);
    const cases = matching(/^\| ([PLVWFS]\d\d) \|/gm, read("engineering/05-验收用例.md"));
    const venues = release.filter((t) => ["T34", "T36", "T37", "T65"].includes(t.id));
    const runs = cases.map((key) => key.startsWith("V") ? venues.length : 1).reduce((a, b) => a + b);
    assert.equal(runs, together ? 109 : 97);
  });
}

test("Deliberate omissions, unknown tasks and cycles in just one branch are blocked", () => {
  assert.throws(() => parseMaster(source.replace("| T03 契约与金额", "| T04 契约与金额")), /Duplicate task/);
  assert.throws(() => parseMaster(source.replace(tasks[0].evidence, "")), /Missing task field/);
  const missing = structuredClone(tasks);
  missing[0].required = ["T99"];
  assert.throws(() => graph(missing, "分批"), /Unknown prerequisite/);
  const cycle = structuredClone(tasks);
  cycle.find((t) => t.id === "T66").extra.同批 = ["T49"];
  assert.throws(() => graph(cycle, "同批"), /Cycle/);
  assert.doesNotThrow(() => graph(cycle, "分批"));
  const early = structuredClone(tasks);
  early.find((t) => t.id === "T30").early = ["T49"];
  assert.throws(() => graph(early, "分批"), /Invalid early dependency/);
  assert.throws(() => graph(tasks, ""), /A2/);
});

test("Offline view includes the current tasks, both batch rules and no remote scripts", () => {
  const html = read(board);
  const data = planData(source);
  assert.ok(data.find(t => t.id === "T01").keys.includes("A4"));
  assert.ok(data.find(t => t.id === "T66").keys.includes("D3"));
  assert.ok(!data.find(t => t.id === "T61").keys.includes("B1"));
  assert.ok(withPlan(html, planData(source)) === html, "Run node scripts/master.mjs --update");
  assert.doesNotMatch(html, /<(?:script|link|img)\b[^>]*(?:src|href)=["']https?:/i);
});
