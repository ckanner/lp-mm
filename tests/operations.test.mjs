import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { master, operationsPlan, parseMaster, planData } from "../scripts/master.mjs";

const read = (path) => readFileSync(new URL(path, master), "utf8");
const source = read(master);
const prd = read("../assets/PRD-LP-MM后台.md");
const cases = read("engineering/05-验收用例.md");
const tasks = parseMaster(source);
const plan = operationsPlan(source, tasks);
const rows = (text, regex) => text.split("\n").filter(s=>regex.test(s)).map(s=>s.split("|").slice(1,-1).map(c=>c.trim()));
const stage = { 首发: "G2", 第二批: "G4", G5: "G5", 之后: "later" };
const deferred = ["TRF-07","WDR-08","DEP-05","DEP-06","EXT-08","RCN-13"];

test("Each operations requirement has exactly one implementation stage, including VIEW and deferred boundaries", () => {
  const contract = rows(prd, /^\| [A-Z]+-\d\d \|/);
  assert.equal(contract.length, 136);
  const count = {G2:0,G4:0,G5:0,later:0,BNF:0};
  const keys = plan.flatMap(b=>b.keys.filter(k=>!k.startsWith("OB")));
  assert.equal(new Set(keys).size,keys.length);
  assert.deepEqual(new Set([...keys,...deferred]), new Set(contract.map(r=>r[0])));
  for(const [id,,phase] of contract){
    const goal = id.startsWith("BNF-") ? "BNF" : stage[phase.split("，")[0]];
    const item = plan.find(b=>b.keys.includes(id));
    count[goal]++;
    if(goal==="later") {
      assert.ok(!item && deferred.includes(id) && source.includes(id));
    } else if(goal==="BNF") {
      assert.equal(item.id,"BG01");
    } else assert.equal(item.stage,goal,id);
  }
  assert.deepEqual(count,{G2:90,G4:5,G5:18,later:6,BNF:17});
  assert.equal(plan.find(b=>b.id==="BG10").needs.includes("BG09"),true);
  assert.deepEqual(planData(source).flatMap(t=>t.operations??[]).sort((a,b)=>a.id.localeCompare(b.id)),plan);
});

test("The 16 scenarios stay distinct from customer sign-offs and have an implementation owner",()=>{
  const originals = rows(prd, /^\| B\d+ \|/);
  const list = rows(cases, /^\| OB\d\d \|/);
  assert.equal(originals.length,16);
  assert.equal(list.length,16);
  for(const [i,[id,owner,proof]] of list.entries()){
    assert.equal(id,"OB"+String(i+1).padStart(2,"0"));
    assert.equal(originals[i][0],"B"+(i+1));
    assert.ok(proof.length > 15 && !proof.includes("已通过"));
    const phase = stage[originals[i][3]];
    assert.equal(plan.find(t=>t.id===owner).stage,phase);
    assert.equal(plan.find(t=>t.keys.includes(id)).stage,phase);
  }
  assert.equal(plan.find(t=>t.id==="BG15").keys.length,13);
});

test("New work is counted once; approval tests and future work stay out of the launch budget",()=>{
  const launch = plan.filter(b=>b.stage==="G2");
  assert.equal(launch.length,15);
  assert.equal(plan.filter(b=>b.stage==="G4").length,3);
  const totals = [0,1].map(k=>launch.reduce((sum,b)=>sum+Number(b.days.split("～")[k]),0));
  assert.deepEqual(totals,[18,29.5]);
  for (const [low,high] of [[291.5,341.5],[300.5,354.5]]) {
    const a = low+totals[0], b = high+totals[1];
    for(const text of [a+"～"+b, a/5+"～"+b/5, (a-260)/5+"～"+(b-260)/5]) assert.ok(source.includes(text),text);
  }
});

test("Missing modules, circular child dependencies, out-of-order parents and disconnected gates fail",()=>{
  for(const [before,after] of [
    ["| BG02 | T38", "| BG03 | T38"],
    ["| BG02 | T38 | BG01", "| BG02 | T38 | BG02"],
    ["| BG10 | T40 | BG09", "| BG10 | T40 | BG07"],
    ["BG11、BG13、BG14 | A+F", "BG11、BG13 | A+F"],
    ["| BG11 | T63 | BG09", "| BG11 | T63 | BG09、BG09"],
    ["SYS-01～03","SYS-03～01"]
  ]) assert.throws(()=>operationsPlan(source.replace(before,after),tasks),before);
});
