import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/wallet-review.json";
import * as wire from "../../src/walletReview";

type Row = Record<string, unknown>;
/** The same with some of its parts replaced. */
const but = (value: Row, patch: Row) => ({ ...value, ...patch });
const refused = (decode: (value: unknown) => unknown, value: unknown) =>
  expect(() => decode(value), JSON.stringify(value).slice(0, 200)).toThrow();

test("服务端样例逐项通过，名单、详情与恢复申请原样保留", () => {
  expect(wire.walletCustomers(sample.customers).items).toHaveLength(4);
  expect(wire.walletCustomers(sample.customers)).toEqual(sample.customers);
  expect(wire.walletApplication(sample.application)).toEqual(sample.application);
  expect(wire.walletApplication(sample.suspended)).toEqual(sample.suspended);
  expect(wire.walletRecoveries(sample.recoveries)).toEqual(sample.recoveries);
  expect(wire.walletRecovery(sample.recovery)).toEqual(sample.recovery);
  expect(wire.walletRecovery(sample.released)).toEqual(sample.released);
  for (const row of [sample.decided, sample.proposed, sample.agreed, sample.expired])
    expect(wire.walletReceipt(row)).toEqual(row);
  expect(wire.fieldLook(sample.fieldLook)).toEqual(sample.fieldLook);
  expect(wire.fieldLook(sample.fieldAgain).disclosure).toBeUndefined();
  expect(wire.walletReceipt(sample.paperAgain)).toEqual(sample.paperAgain);
});

test("名单重号、有版本却说没有资料、没有版本却说已提交，一律拒绝", () => {
  const [first, , third] = sample.customers.items as unknown as [Row, Row, Row];
  const page = (...items: Row[]) => ({ ...sample.customers, items });
  for (const row of [
    but(first, { content: "NONE" }),
    but(first, { version: "" }),
    but(first, { status: "UNSUBMITTED" }),
    but(first, { applicationId: "", kind: "" }),
    but(third, { kind: "BUSINESS" }),
    but(third, { version: "1" }),
    but(third, { content: "SHOWN" }),
    but(first, { status: "OPEN" }),
    but(first, { balance: "-1" }),
    but(first, { name: "长".repeat(8193) }),
    but(first, { name: null }),
    but(first, { passport: "E1" }),
  ])
    refused(wire.walletCustomers, page(row));
  refused(wire.walletCustomers, page(first, first));
  const [item] = sample.recoveries.items;
  refused(wire.walletRecoveries, { ...sample.recoveries, items: [item, item] });
});

test("看不到内容、未看完附件或不能预览时，服务端给出的动作自相矛盾即拒绝整页", () => {
  const row = sample.application;
  const paper = "00000000-0000-4000-8000-000000000001";
  for (const patch of [
    { unseen: [paper] },
    { preview: "UNAVAILABLE" },
    { content: "LOCKED" },
    { content: "LOCKED", actions: [] },
    { content: "LOCKED", fields: [], actions: ["REJECT"] },
    { content: "LOCKED", fields: [], actions: ["RESUME"] },
    { content: "LOCKED", fields: [], actions: ["RELEASE"] },
    { actions: ["REJECT"], unseen: ["other"] },
    { papers: [...row.papers, ...row.papers] },
    { events: [...row.events, ...row.events] },
    { actions: ["REJECT", "REJECT"] },
    { checklist: { ...row.checklist, items: [row.checklist.items[0], row.checklist.items[0]] } },
  ])
    refused(wire.walletApplication, but(row, patch));
  expect(
    wire.walletApplication(but(row, { content: "LOCKED", fields: [], actions: [] })).content,
  ).toBe("LOCKED");
  const paired = sample.suspended;
  refused(wire.walletApplication, but(paired, { content: "LOCKED", fields: [], actions: [] }));
  expect(wire.walletApplication(but(paired, { actions: [], disputed: true })).disputed).toBe(true);
  refused(wire.walletApplication, but(paired, { disputed: true }));
  refused(wire.walletApplication, but(paired, { owners: [...paired.owners, ...paired.owners] }));
  refused(wire.walletApplication, but(paired, { reviews: [paired.reviews[0], paired.reviews[0]] }));
});

test("等待第二位时不得带出第一位的理由，结束以后才有", () => {
  const [waiting, done] = sample.suspended.reviews as unknown as [Row, Row];
  const given = (patch: Row) => but(sample.suspended, { reviews: [but(waiting, patch), done] });
  refused(wire.walletApplication, given({ reasonCode: "CHECK_CLEARED" }));
  refused(wire.walletApplication, given({ reference: "CASE-7" }));
  expect(wire.walletApplication(given({ state: "EXPIRED", reference: "CASE-7" }))).toBeTruthy();
  refused(wire.walletRecovery, but(sample.recovery, { agreedReason: "资料一致" }));
  refused(wire.walletRecovery, but(sample.recovery, { reason: "资料一致" }));
});

test("恢复申请被拦住或证件未看完时不得给出同意", () => {
  const row = sample.recovery;
  for (const patch of [
    { actions: ["AGREE", "REFUSE"] },
    { actions: ["AGREE"], blocked: "" },
    { actions: ["AGREE"], unseen: [], blocked: "SAME_PERSON" },
    { actions: ["REFUSE", "REFUSE"] },
    { unseen: ["other"] },
    { enrolled: row.papers },
  ])
    refused(wire.walletRecovery, but(row, patch));
  expect(
    wire.walletRecovery(but(row, { actions: ["AGREE", "REFUSE"], blocked: "", unseen: [] }))
      .actions,
  ).toHaveLength(2);
});

test("决定按动作核对必填与多余的内容，不合规的不出页面", () => {
  for (const row of [sample.decision, sample.proposal, sample.consent, sample.approval])
    expect(wire.walletDecision(row)).toEqual(row);
  const suspend = but(sample.decision, { action: "SUSPEND", customerReason: "" });
  expect(wire.walletDecision(suspend)).toEqual(suspend);
  for (const [row, patch] of [
    [sample.approval, { reasonCode: "SEEN" }],
    [sample.approval, { checklistVersion: "" }],
    [sample.approval, { checklist: [] }],
    [sample.approval, { checklist: ["nameMatches", "nameMatches"] }],
    [sample.approval, { reference: "" }],
    [sample.approval, { customerReason: "通过" }],
    [sample.decision, { reasonCode: "" }],
    [sample.decision, { reasonCode: "blurred" }],
    [sample.decision, { reasonCode: "A".repeat(49) }],
    [sample.decision, { reasonCode: "ATTACHMENTS_NOT_VIEWED" }],
    [sample.decision, { customerReason: " " }],
    [sample.decision, { customerReason: "长".repeat(501) }],
    [sample.decision, { note: "长".repeat(2001) }],
    [sample.decision, { checklistVersion: "1" }],
    [sample.decision, { checklist: ["nameMatches"] }],
    [sample.decision, { action: "SUSPEND" }],
    [sample.decision, { action: "SUSPEND", customerReason: " " }],
    [sample.decision, { pairId: "wallet-resume-1", consent: "AGREE" }],
    [sample.proposal, { note: " " }],
    [sample.proposal, { consent: "AGREE" }],
    [sample.proposal, { pairId: "wallet-resume-0" }],
    [sample.consent, { pairId: sample.consent.operationId }],
  ] as [Row, Row][])
    refused(wire.walletDecision, but(row, patch));
  expect(wire.pairs("RELEASE")).toBe(true);
  expect(wire.pairs("CLOSE")).toBe(false);
  expect(wire.recoveryDecision(sample.agreement)).toEqual(sample.agreement);
  expect(wire.recoveryDecision(sample.refusal)).toEqual(sample.refusal);
  refused(wire.recoveryDecision, but(sample.agreement, { expectedVersion: "0" }));
  refused(wire.recoveryDecision, but(sample.agreement, { expectedVersion: undefined }));
  refused(wire.recoveryDecision, but(sample.agreement, { reason: " " }));
  refused(wire.recoveryDecision, but(sample.agreement, { reason: "长".repeat(501) }));
});

test("查看附件只能指向一份申请或一份恢复申请，回执只认查看与决定", () => {
  expect(wire.fieldView(sample.fieldView)).toEqual(sample.fieldView);
  expect(wire.paperView(sample.paperView)).toEqual(sample.paperView);
  expect(wire.paperView(sample.proofView)).toEqual(sample.proofView);
  for (const patch of [{ version: "" }, { applicationId: "" }, { recoveryId: "R1" }, { page: "0" }])
    refused(wire.paperView, but(sample.paperView, patch));
  refused(wire.paperView, but(sample.proofView, { recoveryId: "" }));
  refused(wire.fieldView, but(sample.fieldView, { section: "" }));
  const { audit } = sample.decided;
  for (const patch of [
    { audit: but(audit, { kind: "STAFF_ADMIN" }) },
    { audit: but(audit, { kind: "WALLET_KYC_DELETE" }) },
    { audit: but(audit, { operationId: "other" }) },
    { audit: but(audit, { section: "users" }) },
    { status: "ACK" },
  ])
    refused(wire.walletReceipt, but(sample.decided, patch));
});

test("图像的页数、单色提示和到期时间都要明确", () => {
  const sheet = { pages: "3", plain: "false", expiresAt: "2026-12-20T08:02:01.000Z" };
  expect(wire.paperPage(sheet)).toEqual({ pages: 3, plain: false });
  expect(wire.paperPage({ ...sheet, plain: "true" }).plain).toBe(true);
  for (const patch of [
    { pages: "" },
    { pages: "0" },
    { pages: "10000" },
    { plain: "" },
    { expiresAt: "" },
  ])
    refused(wire.paperPage, but(sheet, patch));
});
