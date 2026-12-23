import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { caseIds, caseReferences, document, parseOctoport, references, taskIds, validate } from "../scripts/octoport.mjs";

// Probes mutate a frozen snapshot, so re-estimating the live plan cannot break them.
const source = readFileSync(new URL("fixtures/octoport-plan.md", import.meta.url), "utf8");
const live = readFileSync(document, "utf8");
const run = (text) => validate(parseOctoport(text));

// Every mutation must really change the document, otherwise the probe proves nothing.
function mutate(...changes) {
  return changes.reduce((text, [from, to]) => {
    const next = text.replace(from, () => to);
    assert.notEqual(next, text, "Mutation did not apply: " + from);
    return next;
  }, source);
}
const rejects = (reason, ...changes) => assert.throws(() => run(mutate(...changes)), reason);
const row = (id) => source.split("\n").find((line) => line.startsWith("| `" + id + "` |"));
const inRow = (id, from, to) => {
  const before = row(id);
  assert.ok(before?.includes(from), id + " lacks " + from);
  return [before, before.replace(from, () => to)];
};

test("The published Octoport plan has 28 slices, 22 OW groups and reconciled totals", () => {
  const plan = run(live);
  assert.deepEqual(plan.tasks.map((t) => t.id).sort(), [...taskIds].sort());
  assert.equal(taskIds.length, 28);
  assert.deepEqual(plan.acceptance.map((c) => c.id), caseIds);
  const external = Object.fromEntries(plan.tasks.filter((t) => t.external.length).map((t) => [t.id, t.external]));
  assert.deepEqual(external, {
    "OC23.1": ["P1"], "OC23.2": ["P2"], "OC23.3": ["P3"],
    OC24: ["P4", "P5", "P6", "T42", "C3", "D1", "D2", "D3", "D4", "D5"],
  });
  assert.deepEqual(references("`OC23.1`～`OC23.3`"), ["OC23.1", "OC23.2", "OC23.3"]);
  assert.deepEqual(caseReferences("`OW01`～`OW05`"), ["OW01", "OW02", "OW03", "OW04", "OW05"]);
});

test("The command line reports success and emits machine readable data", () => {
  const script = fileURLToPath(new URL("../scripts/octoport.mjs", import.meta.url));
  const data = JSON.parse(execFileSync(process.execPath, [script, "--json"], { encoding: "utf8" }));
  assert.equal(data.tasks.length, 28);
  assert.equal(data.acceptance.length, 22);
  assert.match(execFileSync(process.execPath, [script], { encoding: "utf8" }), /28 个切片/);
});

test("Dependency cycles, inversions and unknown or repeated prerequisites fail", () => {
  rejects(/Cycle .*OC01/, inRow("OC01", "| — |", "| `OC03` |"));
  rejects(/Milestone inversion OC07 \(M1\) → OC16 \(M0\)/, inRow("OC16", "| `OC01` |", "| `OC01`、`OC07` |"));
  rejects(/Unknown prerequisite OC99 → OC03/, inRow("OC03", "| `OC01` |", "| `OC99` |"));
  rejects(/Unknown prerequisite P7 → OC23\.1/, inRow("OC23.1", "`P1`", "`P7`"));
  rejects(/Duplicate prerequisite OC03/, inRow("OC03", "| `OC01` |", "| `OC01`、`OC01` |"));
});

test("The mermaid graph must match the prerequisite column edge by edge", () => {
  rejects(/Mermaid edges differ/, ["    OC13 --> OC14\n", ""]);
  rejects(/Mermaid edges differ/, ["    OC13 --> OC14\n", "    OC13 --> OC14\n    OC07 --> OC14\n"]);
  rejects(/Duplicate entry: Mermaid edges/, ["    OC13 --> OC14\n", "    OC13 --> OC14\n    OC13 --> OC14\n"]);
  rejects(/Mermaid edges differ/, inRow("OC14", "| `OC13` |", "| `OC13`、`OC07` |"));
  rejects(/Undeclared mermaid node OC99/, ["OC13 --> OC14\n", "OC99 --> OC14\n"]);
  rejects(/Unrecognized mermaid line/, ["OC13 --> OC14\n", "OC13 -.-> OC14\n"]);
});

test("A missing or extra slice fails", () => {
  rejects(/Expected 28 slices/, [row("OC19") + "\n", ""]);
  rejects(/Duplicate task OC18/, [row("OC19"), row("OC18")]);
  rejects(/Task IDs differ/, [row("OC19"), row("OC19").replace("`OC19`", "`OC25`")]);
});

test("Wrong person-days, subtotals and summaries fail exactly", () => {
  rejects(/Milestone subtotal M1/, inRow("OC04", "4～5", "4～5.5"));
  rejects(/Invalid person-days 5\.2/, inRow("OC04", "4～5", "4～5.2"));
  rejects(/Invalid person-day range/, inRow("OC04", "4～5", "5～4"));
  rejects(/Invalid owner OC04/, inRow("OC04", "A · ", "Z · "));
  rejects(/Milestone subtotal M0/, ["| `18～24` |", "| `18～24.5` |"]);
  rejects(/Heading subtotal M2/, ["（`33～42.5` 人日）", "（`33～42` 人日）"]);
  rejects(/Milestone task list M0/, ["`OC03`、`OC16` | `18～24`", "`OC03` | `18～24`"]);
  rejects(/Summary M0～M4 base/, ["**106～137** | **21.2～27.4**", "**106～137.5** | **21.2～27.5**"]);
  rejects(/Summary lead A/, ["`46.0～60.5`", "`46.5～60.5`"]);
  rejects(/Summary lead count B/, ["| 6 个切片（", "| 5 个切片（"]);
  rejects(/Summary M0～M4 total/, ["**121～160**", "**121～161**"]);
  rejects(/Summary M5/, ["| **20～35** |", "| **20～36** |"]);
  rejects(/Summary grand total/, ["**141～195**", "**141～196**"]);
  rejects(/Summary weeks/, ["**21.2～27.4**", "**21.2～27.5**"]);
  rejects(/Summary formula M0～M4/, ["M1(`23.5～30`)", "M1(`23～30`)"]);
  rejects(/Summary lead formula/, ["`60.5 + 38.5 + 38.0 = 137.0`", "`60.5 + 38.0 + 38.5 = 137.0`"]);
  rejects(/Summary OC22 deduction/, ["`4.5～6` 人日）", "`4～6` 人日）"]);
  rejects(/Preamble differs/, ["基础 `106～137` 人日", "基础 `106～138` 人日"]);
});

test("OW groups stay complete, unique and owned by existing slices", () => {
  rejects(/Duplicate entry: OW IDs/, ["| `OW02` | `OC04`", "| `OW01` | `OC04`"]);
  rejects(/Expected 22 OW groups/, [row("OW22"), ""]);
  rejects(/Unknown OW owner OC99 in OW01/, inRow("OW01", "`OC17`", "`OC99`"));
  rejects(/OW without owner or description OW01/, inRow("OW01", "`OC04`、`OC17`", "—"));
  rejects(/Unknown OW OW23 in OC04/, inRow("OC04", "`OW02`", "`OW23`"));
  rejects(/Invalid OW reference/, inRow("OC17", "`OW01`～`OW05`", "`OW05`～`OW01`"));
});

test("Every ownership in §5 is referenced by that slice, while extra references are allowed", () => {
  // OC22 references OW20 without owning it.
  assert.ok(run(source).tasks.find((t) => t.id === "OC22").cases.includes("OW20"));
  rejects(/OW owner OC18 does not reference OW01/, inRow("OW01", "`OC17`", "`OC18`"));
  rejects(/OW owner OC21 does not reference OW15/, inRow("OC21", "`OW15`、", ""));
  rejects(/OW owner OC15\.1 does not reference OW21/, inRow("OC15.1", "、`OW21`", ""));
  rejects(/OW owner OC24 does not reference OW22/, inRow("OC24", "`OW22`；", ""));
  rejects(/Duplicate OW owner OW01/, inRow("OW01", "`OC17`", "`OC04`"));
});

test("Indented, emphasised or detached rows cannot hide outside the parsed tables", () => {
  for (const extra of [
    "  " + row("OC19"), "\n" + row("OC19"), "\n| **`OC25`** | x |", "\n |  OC25 | x |",
  ]) {
    rejects(/Task row outside the parsed tables/, [row("OC19"), row("OC19") + "\n" + extra]);
  }
  for (const extra of ["  " + row("OW22"), "\n" + row("OW22"), "\n**x**\n\n| **OW23** | x |"]) {
    rejects(/OW row outside the parsed table/, [row("OW22"), row("OW22") + "\n" + extra]);
  }
});

test("Rows without the optional leading pipe are still table rows and are rejected", () => {
  for (const extra of ["`OC25` | x |", "\n  **OC25** | x |", "\n> OC19 | x |", "\n[OC25](x.md) | x |"]) {
    rejects(/Task row outside the parsed tables/, [row("OC19"), row("OC19") + "\n" + extra]);
  }
  for (const extra of ["`OW23` | `OC04` | x", "\nOW22 | x |"]) {
    rejects(/OW row outside the parsed table/, [row("OW22"), row("OW22") + "\n" + extra]);
  }
  // Removing only the leading pipe of a real row ends the parsed table there.
  rejects(/Task row outside|Expected 28 slices|fields/, [row("OC19"), row("OC19").slice(2)]);
});

test("Each remaining structural guard rejects its own mutation", () => {
  const node = '        OC07["OC07 Ops KYC初审页"]\n';
  rejects(/Mermaid milestone differs for OC07/, [node, ""], ['        OC01["OC01', node + '        OC01["OC01']);
  rejects(/Mermaid nodes differ/, [node, node + '        OC099["OC99 x"]\n']);
  rejects(/Invalid mermaid node/, [node, node + node]);
  rejects(/Summary M5 scope/, ["+ `OC24`", "+ `OC22`"]);
  rejects(/Summary M0～M4 scope/, ["`OC01`～`OC22`（24", "`OC01`～`OC21`（24"]);
  rejects(/Summary M0～M4 count/, ["（24 个切片）", "（23 个切片）"]);
  rejects(/Summary rows/, ["| **M5 真实厂商与放行** |", "| **M5 放行** |"]);
  rejects(/Milestone table rows/, ["| **M5** |", "| **M6** |"]);
  rejects(/Milestone headings/, ["\n## 4.", "\n### 3.7 M5 · 空节（`1～1` 人日）\n\n| 编号 | 任务名 | 主责 · 人日 | 前置 | 交付内容 | 验收与必备反例 |\n|---|---|---|---|---|---|\n\n## 4."]);
  rejects(/Invalid milestone heading/, ["### 3.6 M5 ·", "### 3.6 末 ·"]);
  rejects(/Unexpected columns/, ["| 编号 | 归属任务 |", "| 编号 | 任务 |"]);
  rejects(/Expected 6 fields/, inRow("OC04", "| `OC04` |", "| `OC04` | x |"));
  rejects(/Missing task field OC04/, inRow("OC04", "钱包独立认证、资金密码、TOTP 与冷静期", ""));
  rejects(/Invalid owner OC04/, inRow("OC04", "A · ", "A+A · "));
  rejects(/Invalid person-day range/, inRow("OC04", "4～5", "0～5"));
  rejects(/OW without owner or description OW01/,
    [row("OW01"), "| `OW01` | `OC04`、`OC17` | |"]);
  rejects(/Missing section ### 1\.2/, ["\n## 2.", "\n## II."]);
  rejects(/Missing table 维度/, ["| 维度 |", "| 范围 |"]);
  rejects(/Invalid person-day range/, inRow("OC04", "4～5", "4-5"));
  rejects(/Missing mermaid graph/, ["```mermaid", "```text"]);
  assert.throws(() => references("OC22～OC01"), /Invalid task range/);
  assert.throws(() => references("P6～P4"), /Invalid range/);
  assert.throws(() => references("P1～D2"), /Invalid range/);
  assert.throws(() => references("OC01、～OC03"), /Invalid reference/);
  assert.throws(() => caseReferences("OW001"), /Invalid OW reference/);
});
