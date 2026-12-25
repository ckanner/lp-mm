import { readFileSync } from "node:fs";
import type { DescMessage } from "@bufbuild/protobuf";
import { describe, expect, test } from "vitest";
import { countries, enUS, walletFormats, zhCN } from "../../gen/wallet_spec";
import {
  amountUnits,
  BeneficiaryPageSchema,
  brand,
  type Conversion,
  type Currency,
  compareAmounts,
  converts,
  countryCodes,
  countryNames,
  decodeWallet,
  encodeWallet,
  file_wallet,
  formatAmount,
  formatUnits,
  isCountry,
  isMessage,
  KycDraftRequestSchema,
  KycDraftSchema,
  kycFields,
  MailRequestSchema,
  NothingSchema,
  problemStatus,
  queries,
  TransactionPageSchema,
  TransactionSchema,
  tidyTarget,
  translate,
  WithdrawalPreviewRequestSchema,
  WithdrawalRequestSchema,
  WithdrawalSchema,
  walletValues,
} from "../../src/wallet";

// pad appends insignificant whitespace to reach a size limit.
type Case = {
  name: string;
  message: string;
  valid: boolean;
  body?: string;
  hex?: string;
  pad?: number;
};
const sampleBody = (row: Case) =>
  row.hex
    ? Uint8Array.from(Buffer.from(row.hex, "hex"))
    : (row.body as string) + " ".repeat(row.pad ?? 0);
const samples: Case[] = JSON.parse(readFileSync("../contracts/examples/wallet.json", "utf8"));
const schemas = new Map<string, DescMessage>(file_wallet.messages.map((row) => [row.name, row]));
const invalid = "钱包消息格式不合法";

test("两端共用的样例覆盖每一种请求与响应消息", () => {
  expect(samples.length).toBeGreaterThanOrEqual(370);
  expect(new Set(samples.map((row) => row.name)).size).toBe(samples.length);
  expect(new Set(samples.filter((row) => row.valid).map((row) => row.message))).toEqual(
    new Set(schemas.keys()),
  );
});

for (const row of samples) {
  test(`钱包共享样例 · ${row.name}`, () => {
    const schema = schemas.get(row.message) as DescMessage;
    const body = sampleBody(row);
    if (!row.valid) {
      expect(() => decodeWallet(schema, body)).toThrow(invalid);
      return;
    }
    const decoded = decodeWallet(schema, body);
    expect(decoded).toStrictEqual(JSON.parse(row.body as string));
    expect(Object.isFrozen(decoded)).toBe(true);
    expect(JSON.parse(encodeWallet(schema, decoded))).toStrictEqual(decoded);
    // Raw bytes from a response take the same path as text.
    expect(decodeWallet(schema, new TextEncoder().encode(body as string))).toStrictEqual(decoded);
  });
}

// The integration tests put the same rows to the rounding rule of the table itself.
const conversions: (Conversion & { name: string; valid: boolean })[] = JSON.parse(
  readFileSync("../contracts/examples/convert.json", "utf8"),
);
for (const row of conversions) {
  test(`兑换舍入 · ${row.name}`, () => {
    expect(converts(row)).toBe(row.valid);
  });
}

test("共享样例里每一笔兑换的金额都与汇率相符", () => {
  const amounts = samples
    .filter((row) => row.valid && /^(ConvertQuote|ConvertOrder|Transaction)$/.test(row.message))
    .map((row) => JSON.parse(row.body as string))
    .filter((row) => row.transactionType === undefined || row.transactionType === "CONVERT")
    .map((row) =>
      row.transactionType === undefined
        ? row
        : {
            ...row,
            fromCurrency: row.requestedCurrency,
            fromAmount: row.requestedAmount,
            toCurrency: row.actualCurrency,
            toAmount: row.actualAmount,
          },
    );
  expect(amounts.length).toBeGreaterThan(8);
  expect(amounts.filter((row) => !converts(row))).toEqual([]);
});

type Part = Parameters<typeof tidyTarget>[0];
const targets: { name: string; part: string; typed: string; sent: string }[] = JSON.parse(
  readFileSync("../contracts/examples/targets.json", "utf8"),
);
for (const { name, part, typed, sent } of targets) {
  test(`收款目标规范化 · ${name}`, () => {
    const network = Object.hasOwn(walletValues.rails, part);
    const tidy = (text: string) => tidyTarget(network ? "address" : (part as Part), text);
    expect(tidy(typed)).toBe(sent);
    expect(tidy(sent)).toBe(sent);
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

  test("开户文案里的持股比例取自契约，不写死", () => {
    const share = `${Number(kycFields.ownershipThreshold)}`;
    const naming = keys.filter((key) =>
      placeholders(zhCN[key as keyof typeof zhCN]).includes("ownership"),
    );
    expect(naming).toHaveLength(5);
    for (const locale of walletValues.locales) {
      for (const key of naming)
        expect(translate(locale, key as keyof typeof zhCN, { max: "20" }), key).toContain(share);
      for (const key of keys.filter((name) => name.startsWith("kyc.")))
        expect(tables[locale]?.[key]?.match(/\d+/g) ?? [], key).not.toContain(share);
    }
  });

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

  test("附件的用途与受益人写在查询参数里，路径参数不重复", () => {
    expect(queries["PUT /wallet/v1/kyc/attachments/:attachmentId"]).toEqual(["slot", "ownerId"]);
    expect(queries["PUT /wallet/v1/recovery/attachments/:attachmentId"]).toEqual(["slot"]);
    expect(problemStatus("UPLOADS_CLOSED")).not.toBe(problemStatus("UNAVAILABLE"));
  });

  test("每个枚举值、KYC 字段和附件槽都有文案", () => {
    const { individual, business } = kycFields;
    const wanted = [
      ...Object.keys(walletValues.problems).map((v) => `problem.${v}`),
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
      ...walletValues.chargeBearers.map((v) => `chargeBearer.${v}`),
      ...walletValues.sessionScopes.map((v) => `sessionScope.${v}`),
      ...walletValues.emailChangeStatuses.map((v) => `emailChangeStatus.${v}`),
      ...walletValues.failureReasons.map((v) => `failureReason.${v}`),
      ...[...Object.keys(walletValues.rails), "INTERNAL"].map((v) => `rail.${v}`),
      ...Object.keys(walletValues.currencies).map((v) => `currency.${v}`),
      ...individual.fields.map((f) => `kyc.field.individual.${f.id}`),
      ...business.fields.map((f) => `kyc.field.business.${f.id}`),
      ...business.owners.fields.map((f) => `kyc.field.owner.${f.id}`),
      ...[
        ...individual.attachments,
        ...business.attachments,
        ...business.owners.attachments,
        ...kycFields.recovery.attachments,
      ].map((a) => `kyc.slot.${a.slot}`),
      ...(["gender", "idType"] as const).flatMap((type) =>
        kycFields.types[type].values.map((v) => `kyc.option.${type}.${v}`),
      ),
      ...[
        "verifyEmail",
        "resetPassword",
        "changeEmailOld",
        "changeEmailNew",
        "verifyBeneficiary",
        "recovery",
        "accountExists",
      ].flatMap((name) => [`mail.${name}.subject`, `mail.${name}.body`]),
      ...kycFields.restrictedCountries.map((code) => `country.${code}`),
      ...walletValues.transactionExport.columns.map((v) => `csv.${v}`),
    ];
    expect(keys.filter((key) => key.startsWith("csv."))).toHaveLength(
      walletValues.transactionExport.columns.length,
    );
    expect(wanted.filter((key) => !keys.includes(key))).toEqual([]);
    for (const key of keys.filter((key) => key.startsWith("country."))) {
      expect(isCountry(key.slice(8)), key).toBe(true);
    }
    for (const key of keys.filter((key) => key.startsWith("mail.") && key.endsWith(".body"))) {
      expect(placeholders(zhCN[key as keyof typeof zhCN]), key).toEqual(
        // Only the notice about an existing account carries nothing that expires.
        key === "mail.accountExists.body"
          ? ["brand", "link"]
          : expect.arrayContaining(["link", "minutes"]),
      );
    }
    // The customer compares the destination before opening the link. The label is
    // typed by whoever asked, so it stands alone and says so, like the two names.
    expect(zhCN["mail.target.bank"].match(/由申请人填写/g)).toHaveLength(2);
    expect(enUS["mail.target.bank"].match(/typed by whoever asked/g)).toHaveLength(2);
    for (const table of [zhCN, enUS]) {
      const lines = table["mail.verifyBeneficiary.body"].split("\n");
      expect(lines).toContain("{label}");
      expect(lines).toContain("{target}");
      expect(placeholders(table["mail.target.bank"])).toEqual(["bank", "holder", "last4", "rail"]);
      expect(placeholders(table["mail.target.chain"])).toEqual(["address", "rail"]);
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

  test("结果未知只引导查询原单，HTTP 状态随问题代码", () => {
    expect(zhCN["problem.RESULT_UNKNOWN"]).toContain("查");
    expect(zhCN["problem.RESULT_UNKNOWN"]).not.toMatch(/重新|重试|再次/);
    expect(enUS["problem.RESULT_UNKNOWN"]).not.toMatch(/resubmit|retry|try again/i);
    expect(problemStatus("RESULT_UNKNOWN")).toBe(503);
    expect(problemStatus("INVALID_CREDENTIALS")).toBe(401);
    for (const status of Object.values(walletValues.problems)) {
      expect(status).toBeGreaterThanOrEqual(400);
      expect(status).toBeLessThan(600);
    }
    expect(zhCN["detailStatus.PARTIAL_REFUNDED"]).toBe("部分到账，其余已退回余额");
  });

  test("兑换文案不许诺价格与成交，不透露平台如何管理风险，查不到时不说没有成交", () => {
    // A conversion promises neither a price nor a result, and tells nothing of the platform.
    const promises = {
      zh: /保证|最优|最佳|滑点|风险|1\s*[:：]\s*1|一比一|市场价|等同|对冲|库存|头寸|模式|15/,
      en: /guarant|best|slippage|risk|1\s*:\s*1|one[- ]to[- ]one|market|same as|hedg|inventory|position|mode|15/i,
    };
    const claims = { zh: /没有成交|未成交|失败/, en: /not made|failed|did not go through/i };
    const about = keys.filter((key) =>
      /^(convert\.|notice\.conversion|problem\.(CONVERT|QUOTE)_)/.test(key),
    ) as (keyof typeof zhCN)[];
    expect(about.length).toBeGreaterThan(50);
    for (const key of about) {
      expect(zhCN[key], key).not.toMatch(promises.zh);
      expect(enUS[key], key).not.toMatch(promises.en);
      // While nothing is found, nobody knows. Only an order that is there settles it.
      if (!/earlier/i.test(key)) {
        expect(zhCN[key], key).not.toMatch(claims.zh);
        expect(enUS[key], key).not.toMatch(claims.en);
      }
    }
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

test("删掉任何一条跨字段规则都会放过某个共享反例", () => {
  const table = walletFormats.rules as unknown as Record<string, unknown[]>;
  for (const [message, rules] of Object.entries(table)) {
    const schema = schemas.get(message) as DescMessage;
    const negatives = samples.filter((row) => !row.valid && row.message === message);
    for (const index of rules.keys()) {
      const [rule] = rules.splice(index, 1);
      try {
        const passes = negatives.some((row) => {
          try {
            decodeWallet(schema, sampleBody(row));
            return true;
          } catch {
            return false;
          }
        });
        expect(passes, `${message} 第 ${index} 条`).toBe(true);
      } finally {
        rules.splice(index, 0, rule);
      }
    }
  }
});

test("缺省字段既不大于零也不等于零，与服务端一致", () => {
  const table = walletFormats.rules as unknown as Record<string, object[]>;
  const rules = table.WithdrawalPreviewRequest as object[];
  const body = '{"rail":"USD_ABA","amount":"1"}';
  const absent = [
    { field: "charge_bearer", zero: true },
    { field: "charge_bearer", positive: true },
    { field: "charge_bearer", equals: "amount" },
    { sum: ["amount", "charge_bearer"], atMost: "amount" },
    { field: "amount", equals: "charge_bearer" },
    { field: "amount", atMost: "charge_bearer" },
    { sum: ["amount", "amount"], atMost: "charge_bearer" },
    { field: "charge_bearer", same: "rail" },
    { field: "rail", same: "charge_bearer" },
    { field: "charge_bearer", same: "charge_bearer" },
  ];
  for (const condition of absent) {
    rules.push({ not: condition });
    try {
      expect(() => decodeWallet(WithdrawalPreviewRequestSchema, body)).not.toThrow();
    } finally {
      rules.pop();
    }
  }
});

test("矩阵最大值草稿在两个方向都能往返", () => {
  const longest = (rows: readonly { id: string; type: string }[]) =>
    Object.fromEntries(
      rows.map((row) => {
        const kind = kycFields.types[row.type as keyof typeof kycFields.types];
        return [row.id, "中".repeat(Math.max("max" in kind ? kind.max : 0, 64))];
      }),
    );
  const { business } = kycFields;
  const id = "a".repeat(64);
  const owners = Array.from({ length: business.owners.max }, (_, index) => ({
    ownerId: `own-${index}`,
    fields: longest(business.owners.fields),
  }));
  const attachment = (slot: string, ownerId: string) => ({
    attachmentId: id,
    slot,
    ownerId,
    mediaType: "application/pdf",
    size: 5242880,
    sha256: id,
    scanStatus: "QUARANTINED",
    uploadedAt: "2026-12-23T08:30:00.000Z",
  });
  const attachments = [
    ...business.attachments.map((row) => attachment(row.slot, "")),
    ...owners.flatMap((owner) =>
      business.owners.attachments.map((row) => attachment(row.slot, owner.ownerId)),
    ),
  ];
  expect([owners.length, attachments.length]).toEqual([20, 26]);
  const shared = {
    applicantType: "BUSINESS",
    schemaVersion: 2,
    fields: longest(business.fields),
    owners,
  };
  const messages: [DescMessage, object][] = [
    [KycDraftRequestSchema, { ...shared, baseRevision: "999999999999999999" }],
    [
      KycDraftSchema,
      {
        ...shared,
        applicationId: id,
        revision: "999999999999999999",
        attachments,
        savedAt: "2026-12-23T08:30:00.000Z",
      },
    ],
  ];
  for (const [schema, value] of messages) {
    const body = encodeWallet(schema, value as never);
    expect(new TextEncoder().encode(body).length).toBeGreaterThan(65536);
    expect(decodeWallet(schema, body)).toStrictEqual(value);
  }
});

test("单页取满且字段最长时仍在该消息的上限内", () => {
  const wide = (length: number) => "中".repeat(length);
  const id = "a".repeat(64);
  const createdAt = "2026-12-23T08:30:00.000Z";
  const money = "999999999999999999.999999";
  const full = <T>(row: T) => Array.from({ length: walletFormats.pageSize }, () => row);
  const nextCursor = "c".repeat(256);
  const transaction = {
    transactionId: id,
    transactionType: "WITHDRAWAL",
    requestedAmount: money,
    requestedCurrency: "USDT",
    actualAmount: "500000000000000000.000000",
    actualCurrency: "USDT",
    feeAmount: "499999999999999999.999999",
    feeCurrency: "USDT",
    createdAt,
    completedAt: createdAt,
    displayStatus: "COMPLETED",
    detailStatus: "PARTIAL_REFUNDED",
    failureReasonCode: "RETURNED_TO_SENDER",
    rail: "TRC20",
    chargedFeeAmount: "100000000000000000.000000",
    refundedAmount: "399999999999999999.999999",
    returnedAmount: "500000000000000000.000000",
  };
  const beneficiary = {
    beneficiaryId: id,
    label: wide(64),
    currency: "USDT",
    rail: "USD_SWIFT",
    holderName: wide(200),
    bankName: wide(200),
    displayTarget: wide(128),
    verified: false,
    createdAt,
    clientBeneficiaryId: id,
  };
  const pages: [DescMessage, object][] = [
    [TransactionPageSchema, { items: full(transaction), nextCursor }],
    [BeneficiaryPageSchema, { items: full(beneficiary), nextCursor }],
  ];
  for (const [schema, value] of pages) {
    const body = encodeWallet(schema, value as never);
    expect(new TextEncoder().encode(body).length).toBeLessThanOrEqual(walletFormats.limits.default);
  }
});

test("提现单与它投影出的交易记录同时合法或同时不合法", () => {
  const createdAt = "2026-12-23T08:30:00.000Z";
  const grid = [0, 1, 2, 8, 9, 10];
  const accepts = (schema: DescMessage, value: object) => {
    try {
      encodeWallet(schema, value as never);
      return true;
    } catch {
      return false;
    }
  };
  for (const [detailStatus, displayStatus] of Object.entries(walletValues.withdrawalStatuses)) {
    let seen = 0;
    for (const fee of [0, 2]) {
      for (let n = 0; n < grid.length ** 4; n += 1) {
        const [settled, charged, refunded, returned] = [1, 6, 36, 216].map(
          (step) => grid[Math.floor(n / step) % grid.length] as number,
        );
        const shared = {
          requestedAmount: "10",
          feeAmount: `${fee}`,
          chargedFeeAmount: `${charged}`,
          refundedAmount: `${refunded}`,
          returnedAmount: `${returned}`,
          rail: "USD_ABA",
          displayStatus,
          detailStatus,
          createdAt,
          ...(displayStatus === "PROCESSING" ? {} : { completedAt: createdAt }),
        };
        const order = {
          ...shared,
          withdrawalId: "w-1",
          clientWithdrawalId: "c-1",
          currency: "USD",
          displayTarget: "****1",
          netAmount: `${10 - fee}`,
          settledAmount: `${settled}`,
        };
        const withdrawal = accepts(WithdrawalSchema, order);
        const row = {
          ...shared,
          transactionId: "w-1",
          transactionType: "WITHDRAWAL",
          requestedCurrency: "USD",
          feeCurrency: "USD",
          ...(settled === 0 ? {} : { actualAmount: `${settled}`, actualCurrency: "USD" }),
        };
        if (accepts(TransactionSchema, row) !== withdrawal) expect(row).toBe(withdrawal);
        if (!withdrawal) continue;
        seen += 1;
        // The amounts do not matter to the reason. Try each with the first that fit.
        for (const failureReasonCode of seen === 1 ? walletValues.failureReasons : [])
          expect(
            accepts(TransactionSchema, { ...row, failureReasonCode }),
            `${detailStatus} ${failureReasonCode}`,
          ).toBe(accepts(WithdrawalSchema, { ...order, failureReasonCode }));
      }
    }
    expect(seen, detailStatus).toBeGreaterThan(0);
  }
}, 120_000);

test("国家都有名称，共享文案优先，其余由浏览器给出", () => {
  for (const [locale, shared, other] of [
    ["zh-CN", zhCN, "法国"],
    ["en-US", enUS, "France"],
  ] as const) {
    const name = countryNames(locale);
    expect(name("FR")).toBe(other);
    expect(name("KP")).toBe(shared["country.KP"]);
    for (const code of countryCodes) expect(name(code), code).not.toBe(code);
  }
  expect(countryCodes.every(isCountry)).toBe(true);
});

test("只有共享文案里的键才算文案", () => {
  expect(isMessage("kyc.save")).toBe(true);
  expect(isMessage("kyc.nothing")).toBe(false);
  expect(isMessage("constructor")).toBe(false);
});
