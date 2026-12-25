import { translate } from "@lpmm/contracts/wallet";
import { expect, test } from "vitest";
import { countriesOf, differences, labelOf, textAt } from "../../src/labels";
import { draftOf } from "../kyc";

const t = (key: Parameters<typeof translate>[1], params = {}) => translate("zh-CN", key, params);

test("服务端给出本页不认识的项目名时只用通用名称，不原样显示", () => {
  const state = { forms: { INDIVIDUAL: { fields: {}, owners: [] } } } as never;
  expect(labelOf(t, state, "firstName")).toBe(t("kyc.field.individual.firstName"));
  expect(labelOf(t, state, "<b>unknown</b>")).toBe(t("kyc.details"));
  expect(textAt(t, "toString")).toBe(t("kyc.details"));
});

test("国家按所选语言排序，名称只算一次", () => {
  const all = countriesOf("en-US");
  expect(countriesOf("en-US")).toBe(all);
  const names = all.map(([, name]) => name);
  expect(names).toEqual([...names].sort(new Intl.Collator("en-US").compare));
  expect(countriesOf("zh-CN").find(([code]) => code === "FR")?.[1]).toBe("法国");
});

test("比较两份资料时不认识的国家代码照原样显示，声明不算不同", () => {
  const mine = draftOf("elsewhere");
  const { city: _, ...rest } = mine.fields;
  const theirs = {
    ...mine,
    fields: { ...rest, nationality: "ZZ", declaration: "true", unknown: "x" },
  };
  expect(differences(t, "zh-CN", mine, theirs)).toEqual([
    {
      name: "city",
      label: t("kyc.field.individual.city"),
      mine: "Sample City",
      theirs: t("kyc.conflict.empty"),
    },
    {
      name: "nationality",
      label: t("kyc.field.individual.nationality"),
      mine: countriesOf("zh-CN").find(([code]) => code === "HK")?.[1],
      theirs: "ZZ",
    },
    { name: "unknown", label: t("kyc.details"), mine: t("kyc.conflict.empty"), theirs: "x" },
  ]);
});
