import { readFileSync } from "node:fs";
import { expect, test } from "vitest";
import {
  checkKyc,
  checkKycDraft,
  isBlank,
  type KycDocument,
  type KycForm,
  type KycPlan,
  kycKind,
  kycOwners,
  kycTypeOf,
  planKyc,
  planKycOwner,
} from "../../src/kyc";

type Change = Record<string, string | null>;
interface Case extends Partial<KycForm> {
  name: string;
  form: string;
  owner?: Change;
  without?: string[];
  extra?: KycDocument[];
  want?: string[];
  draft?: string[];
}
const samples = JSON.parse(readFileSync("../contracts/examples/kyc.json", "utf8")) as {
  today: string;
  forms: Record<string, KycForm>;
  cases: (Omit<Case, "fields"> & { fields?: Change })[];
};

const changed = (values: Readonly<Record<string, string>>, by: Change = {}) =>
  Object.fromEntries(
    Object.entries({ ...values, ...by }).filter((e): e is [string, string] => e[1] !== null),
  );

// Both ends run the same samples and must report the same names in the same order.
test("双端对同一组样例给出相同的字段", () => {
  expect(samples.cases.length).toBeGreaterThanOrEqual(150);
  for (const c of samples.cases) {
    const base = samples.forms[c.form] as KycForm;
    const owners = c.owners ?? base.owners ?? [];
    const documents = [...(c.documents ?? base.documents), ...(c.extra ?? [])];
    const form: KycForm = {
      applicantType: c.applicantType ?? base.applicantType,
      fields: changed(base.fields, c.fields),
      owners: owners.map((o, i) => (i ? o : { ...o, fields: changed(o.fields, c.owner) })),
      documents: documents.filter((d) => !c.without?.includes(d.slot)),
    };
    expect(checkKycDraft(form), c.name).toEqual(c.draft ?? []);
    const got = checkKyc(form, samples.today);
    if (c.want) expect(got, c.name).toEqual(c.want);
    else expect(got, c.name).toContain("owners");
  }
});

test("对象自带的名称不当作答案或申请类型", () => {
  const form = { fields: {}, owners: [], documents: [] };
  expect(checkKyc({ ...form, applicantType: "constructor" }, samples.today)).toEqual([
    "applicantType",
  ]);
  expect(checkKyc({ ...form, applicantType: "INDIVIDUAL" }, samples.today)).toContain("firstName");
});

const ids = ({ questions }: KycPlan, must?: boolean) =>
  questions.filter((q) => must === undefined || q.must === must).map((q) => q.id);
const slots = ({ papers }: KycPlan) => papers.map((paper) => paper.slot);

test("要问的项目与校验用同一份规则：完整样例全部问到，必填缺一即报错", () => {
  for (const [name, sample] of Object.entries(samples.forms)) {
    const form = { ...sample, owners: sample.owners ?? [] };
    const plan = planKyc(form.applicantType as "INDIVIDUAL", form.fields);
    expect(ids(plan), name).toEqual(expect.arrayContaining(Object.keys(form.fields)));
    const wanted = form.documents.filter((d) => !d.ownerId).map((d) => d.slot);
    expect(slots(plan), name).toEqual(expect.arrayContaining(wanted));
    for (const id of ids(plan, true)) {
      const fields = Object.fromEntries(Object.entries(form.fields).filter(([key]) => key !== id));
      expect(checkKyc({ ...form, fields }, samples.today), id).toContain(id);
    }
    for (const id of ids(plan, false)) {
      const fields = Object.fromEntries(Object.entries(form.fields).filter(([key]) => key !== id));
      expect(checkKyc({ ...form, fields }, samples.today), id).toEqual([]);
    }
  }
});

test("条件不成立的项目不问，可选的照常问，类型随答案改变", () => {
  const china = planKyc("INDIVIDUAL", { nationality: "CN", residenceCountry: "CN" });
  const nobody = planKyc("INDIVIDUAL", {});
  expect(ids(china)).toContain("chinaIdNumber");
  expect(slots(china)).toContain("chinaIdFront");
  expect(ids(nobody)).not.toContain("chinaIdNumber");
  expect(slots(nobody)).not.toContain("chinaIdFront");
  expect(ids(nobody, false)).toEqual(["middleName", "state", "postalCode"]);
  const state = (country: string) =>
    planKyc("INDIVIDUAL", { residenceCountry: country }).questions.find((q) => q.id === "state");
  expect(state("US")).toMatchObject({ type: "usState", must: true });
  expect(state("CA")?.type).toBe("text");
  expect(ids(planKycOwner({ ownership: "true" }))).toContain("percent");
  expect(ids(planKycOwner({ ownership: "false" }))).not.toContain("percent");
  expect(slots(planKycOwner({}))).toEqual(["ownerId"]);
  expect(planKyc("BUSINESS", {}).papers).toContainEqual({ slot: "amlPolicy", must: false });
});

test("人数上限、控件信息、空白与字段类型取自同一份资料", () => {
  expect(kycOwners("BUSINESS")).toEqual({ min: 1, max: 20 });
  expect(kycOwners("INDIVIDUAL")).toEqual({ min: 0, max: 0 });
  expect(kycKind("gender").values).toEqual(["MALE", "FEMALE", "OTHER"]);
  expect([isBlank(" \n"), isBlank(""), isBlank("a")]).toEqual([true, true, false]);
  expect(kycTypeOf("BUSINESS", "percent", true)).toBe("percent");
  expect(kycTypeOf("INDIVIDUAL", "declaration", false)).toBe("accepted");
  expect(kycTypeOf("INDIVIDUAL", "percent", false)).toBe("text");
});
