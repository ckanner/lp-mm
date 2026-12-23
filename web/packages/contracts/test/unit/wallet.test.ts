import { readFileSync } from "node:fs";
import type { DescMessage } from "@bufbuild/protobuf";
import { describe, expect, test } from "vitest";
import { countries, enUS, walletFormats, zhCN } from "../../gen/wallet_spec";
import {
  amountUnits,
  brand,
  type Currency,
  compareAmounts,
  decodeWallet,
  encodeWallet,
  file_wallet,
  formatAmount,
  formatUnits,
  isCountry,
  kycFields,
  MailRequestSchema,
  NothingSchema,
  translate,
  WithdrawalPreviewRequestSchema,
  WithdrawalRequestSchema,
  walletValues,
} from "../../src/wallet";

type Case = { name: string; message: string; valid: boolean; body?: string; hex?: string };
const samples: Case[] = JSON.parse(readFileSync("../contracts/examples/wallet.json", "utf8"));
const schemas = new Map<string, DescMessage>(file_wallet.messages.map((row) => [row.name, row]));
const invalid = "钱包消息格式不合法";

test("两端共用的样例覆盖每一种请求与响应消息", () => {
  expect(samples.length).toBeGreaterThanOrEqual(150);
  expect(new Set(samples.map((row) => row.name)).size).toBe(samples.length);
  expect(new Set(samples.filter((row) => row.valid).map((row) => row.message))).toEqual(
    new Set(schemas.keys()),
  );
});

for (const row of samples) {
  test(`钱包共享样例 · ${row.name}`, () => {
    const schema = schemas.get(row.message) as DescMessage;
    const body = row.hex ? Uint8Array.from(Buffer.from(row.hex, "hex")) : (row.body as string);
    if (!row.valid) {
      expect(() => decodeWallet(schema, body)).toThrow(invalid);
      return;
    }
    const decoded = decodeWallet(schema, body);
    expect(decoded).toStrictEqual(JSON.parse(row.body as string));
    expect(Object.isFrozen(decoded)).toBe(true);
    expect(JSON.parse(encodeWallet(schema, decoded))).toStrictEqual(decoded);
    // Raw bytes from a response take the same path as text.
    expect(decodeWallet(schema, new TextEncoder().encode(row.body))).toStrictEqual(decoded);
  });
}

test("描述符中的每个字符串字段都有格式声明，且没有多余声明", () => {
  const wanted = file_wallet.messages.flatMap((message) =>
    message.fields
      .filter((field) =>
        field.fieldKind === "list"
          ? field.listKind === "scalar" && field.scalar === 9
          : field.fieldKind === "scalar" && field.scalar === 9,
      )
      .map((field) => `${message.name}.${field.name}`),
  );
  expect(Object.keys(walletFormats.fields).sort()).toEqual(wanted.sort());
});

test("解码结果逐层冻结，错误不回显原值", () => {
  const page = decodeWallet(
    schemas.get("KycDraftRequest") as DescMessage,
    '{"baseRevision":"0","applicantType":"BUSINESS","schemaVersion":1,"fields":{},"owners":[{"ownerId":"o1","fields":{}}]}',
  ) as unknown as { owners: { fields: object }[] };
  expect(Object.isFrozen(page.owners[0]?.fields)).toBe(true);
  let message = "";
  try {
    decodeWallet(MailRequestSchema, '{"email":"private-value"}');
  } catch (error) {
    message = String(error);
  }
  expect(message).toContain(invalid);
  expect(message).not.toContain("private-value");
  // Messages of other schemas have no format table and fail closed.
  const foreign = { ...NothingSchema, typeName: "lpmm.Other" };
  expect(() => decodeWallet(foreign, "{}")).toThrow(invalid);
});

test("编码与解码同样严格", () => {
  expect(encodeWallet(MailRequestSchema, { email: "a@example.test" })).toBe(
    '{"email":"a@example.test"}',
  );
  const cycle: Record<string, unknown> = {};
  cycle.self = cycle;
  for (const value of [{}, { email: "" }, { email: "a@example.test", extra: 1 }, cycle]) {
    expect(() => encodeWallet(MailRequestSchema, value as { email: string })).toThrow(invalid);
  }
  expect(() =>
    encodeWallet(WithdrawalPreviewRequestSchema, { rail: "USD_ABA", amount: "1.001" }),
  ).toThrow(invalid);
  const destination = { beneficiaryId: "b-1" };
  const request = {
    clientWithdrawalId: "cw-1",
    amount: "1.5",
    feeRevision: "1",
    saveBeneficiary: false,
    contactEmail: "a@example.test",
    fundPassword: "fund-password",
    otp: "123456",
    ...destination,
  };
  expect(JSON.parse(encodeWallet(WithdrawalRequestSchema, request))).toEqual(request);
});

test("金额只用整数系数比较和格式化", () => {
  expect(amountUnits("10.5", "USD")).toBe(1050n);
  expect(amountUnits("0", "USDT", true)).toBe(0n);
  expect(compareAmounts("9007199254740993.000001", "9007199254740993.000002", "USDT")).toBe(-1);
  expect(compareAmounts("2", "1.99", "USD")).toBe(1);
  expect(compareAmounts("1.50", "1.5", "USD")).toBe(0);
  expect(formatAmount("7", "USD")).toBe("7.00");
  expect(formatUnits(1n, "USDT")).toBe("0.000001");
  for (const run of [
    () => amountUnits("0", "USD"),
    () => amountUnits("1.001", "USD"),
    () => amountUnits("1", "BTC" as Currency),
    () => formatUnits(-1n, "USD"),
  ]) {
    expect(run).toThrow(invalid);
  }
});

test("国家代码按 ISO 3166-1 alpha-2 完整清单判断", () => {
  expect(countries.codes).toHaveLength(249);
  expect(new Set(countries.codes).size).toBe(249);
  expect(countries.codes.every((code) => /^[A-Z]{2}$/.test(code))).toBe(true);
  expect(isCountry("HK")).toBe(true);
  expect(isCountry("XX")).toBe(false);
  expect(isCountry("hk")).toBe(false);
});

describe("中英双语文案", () => {
  const tables: Record<string, Record<string, string>> = { "zh-CN": zhCN, "en-US": enUS };
  const placeholders = (value: string) => [...value.matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort();
  const keys = Object.keys(zhCN);

  test("键集合与占位符一致，没有空文案，品牌不写死", () => {
    expect(Object.keys(tables)).toEqual([...walletValues.locales]);
    expect(Object.keys(enUS).sort()).toEqual(keys.toSorted());
    const written = [brand.name, brand.legalName, brand.supportEmail, brand.webOrigin];
    for (const key of keys) {
      const [zh, en] = [tables["zh-CN"]?.[key] ?? "", tables["en-US"]?.[key] ?? ""];
      expect(placeholders(en), key).toEqual(placeholders(zh));
      for (const value of [zh, en]) {
        expect(value.trim(), key).not.toBe("");
        for (const fixed of written) {
          expect(value.toLowerCase(), key).not.toContain(fixed.toLowerCase());
        }
      }
    }
  });

  test("每个枚举值、KYC 字段和附件槽都有文案", () => {
    const { individual, business } = kycFields;
    const wanted = [
      ...walletValues.problems.map((v) => `problem.${v}`),
      ...walletValues.kycStatuses.map((v) => `kycStatus.${v}`),
      ...walletValues.kycStages.map((v) => `stage.${v}`),
      ...walletValues.stageStatuses.map((v) => `stageStatus.${v}`),
      ...walletValues.scanStatuses.map((v) => `scanStatus.${v}`),
      ...walletValues.recoveryKinds.map((v) => `recoveryKind.${v}`),
      ...walletValues.recoveryStatuses.map((v) => `recoveryStatus.${v}`),
      ...walletValues.applicantTypes.map((v) => `applicantType.${v}`),
      ...walletValues.transactionTypes.map((v) => `transactionType.${v}`),
      ...walletValues.displayStatuses.map((v) => `displayStatus.${v}`),
      ...Object.keys({
        ...walletValues.depositStatuses,
        ...walletValues.withdrawalStatuses,
        ...walletValues.convertStatuses,
      }).map((v) => `detailStatus.${v}`),
      ...walletValues.failureReasons.map((v) => `failureReason.${v}`),
      ...[...Object.keys(walletValues.rails), "INTERNAL"].map((v) => `rail.${v}`),
      ...Object.keys(walletValues.currencies).map((v) => `currency.${v}`),
      ...individual.fields.map((f) => `kyc.field.individual.${f.id}`),
      ...business.fields.map((f) => `kyc.field.business.${f.id}`),
      ...business.owners.fields.map((f) => `kyc.field.owner.${f.id}`),
      ...[...individual.attachments, ...business.attachments, ...business.owners.attachments].map(
        (a) => `kyc.slot.${a.slot}`,
      ),
      ...(["gender", "idType", "ownerRole"] as const).flatMap((type) =>
        kycFields.types[type].values.map((v) => `kyc.option.${type}.${v}`),
      ),
      ...["verifyEmail", "resetPassword", "changeEmail", "verifyBeneficiary", "recovery"].flatMap(
        (name) => [`mail.${name}.subject`, `mail.${name}.body`],
      ),
      ...kycFields.restrictedCountries.map((code) => `country.${code}`),
    ];
    expect(wanted.filter((key) => !keys.includes(key))).toEqual([]);
    for (const key of keys.filter((key) => key.startsWith("country."))) {
      expect(isCountry(key.slice(8)), key).toBe(true);
    }
    for (const key of keys.filter((key) => key.startsWith("mail.") && key.endsWith(".body"))) {
      expect(placeholders(zhCN[key as keyof typeof zhCN]), key).toEqual(
        expect.arrayContaining(["link", "minutes"]),
      );
    }
  });

  test("未知出款只说核查中，登录失败统一答复", () => {
    expect(zhCN["detailStatus.UNKNOWN_RECONCILING"]).toContain("核查");
    expect(zhCN["detailStatus.UNKNOWN_RECONCILING"]).not.toMatch(/失败|未成功|重新|重试|再次/);
    expect(enUS["detailStatus.UNKNOWN_RECONCILING"]).toContain("Processing");
    expect(enUS["detailStatus.UNKNOWN_RECONCILING"]).not.toMatch(
      /fail|unsuccess|resubmit|retry|again/i,
    );
    expect(zhCN["problem.INVALID_CREDENTIALS"]).toBe("邮箱或密码错误");
    expect(enUS["problem.INVALID_CREDENTIALS"]).toBe("Incorrect email or password");
  });

  test("受限国家和品牌在渲染时填入，缺少参数即失败", () => {
    const zh = translate("zh-CN", "kyc.field.individual.restrictedCountryTies");
    const en = translate("en-US", "kyc.field.business.restrictedCountryTies");
    for (const code of kycFields.restrictedCountries) {
      expect(zh).toContain(zhCN[`country.${code}` as keyof typeof zhCN]);
      expect(en).toContain(enUS[`country.${code}` as keyof typeof enUS]);
    }
    expect(
      translate("en-US", "mail.verifyEmail.body", { link: "https://x.test/t", minutes: "30" }),
    ).toContain("https://x.test/t");
    expect(translate("en-US", "mail.recovery.subject")).toContain(brand.name);
    expect(() => translate("zh-CN", "mail.verifyEmail.body")).toThrow(invalid);
  });
});
