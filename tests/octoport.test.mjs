import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { caseIds, caseReferences, document, parseOctoport, references, taskIds, validate } from "../scripts/octoport.mjs";

const source = readFileSync(document, "utf8");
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
  const plan = run(source);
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
