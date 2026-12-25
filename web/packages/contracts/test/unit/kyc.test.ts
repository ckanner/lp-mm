import { readFileSync } from "node:fs";
import { expect, test } from "vitest";
import { checkKyc, checkKycDraft, type KycDocument, type KycForm } from "../../src/kyc";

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
