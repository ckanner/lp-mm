import { kycFields } from "@lpmm/contracts/wallet";
import { afterEach, expect, test, vi } from "vitest";
import type { Input } from "../../src/api";
import { createApplication, type Upload } from "../../src/application";
import { WalletFailure } from "../../src/session";
import { draftOf, forms, image, kycServer, paperOf } from "../kyc";
import { account } from "../sample";

function start(...args: Parameters<typeof kycServer>) {
  const { server, gateway } = kycServer(...args);
  const check = vi.fn();
  const app = createApplication(gateway, check);
  app.own(account.uid);
  if (args[0]) app.accept(args[0]);
  const pump = () => {
    const tasks: Promise<unknown>[] = [];
    app.pump(account, (task) => tasks.push(task().catch(() => undefined)));
    return Promise.all(tasks);
  };
  const saves = () => gateway.call.mock.calls.filter(([name]) => name === "saveKycDraft");
  return { server, gateway, check, app, pump, saves };
}
const flush = () => new Promise((done) => setTimeout(done));
const lost = new TypeError("lost");
const long = "x".repeat(5000);
afterEach(() => vi.restoreAllMocks());

test("只送出当前条件要求的内容，条件不再成立的答案留在本页但不提交", async () => {
  const { app, server } = start();
  expect(app.content()).toBeUndefined();
  expect(app.review()).toEqual([]);
  app.write("firstName", "ignored before a type is chosen");
  app.choose("INDIVIDUAL");
  for (const [name, value] of Object.entries(forms.china.fields)) app.write(name, value);
  expect(app.value("chinaIdNumber")).toBe(forms.china.fields.chinaIdNumber);
  app.write("nationality", "HK");
  app.write("residenceCountry", "HK");
  app.write("idIssuingCountry", "HK");
  app.write("middleName", "");
  await app.save(account);
  expect(server.draft?.fields).not.toHaveProperty("chinaIdNumber");
  expect(server.draft?.fields).not.toHaveProperty("middleName");
  // Not ticked by a page, and so not kept for the next one either.
  expect(server.draft?.fields).not.toHaveProperty("declaration");
  expect(app.unsaved()).toBe(false);
  expect(app.value("chinaIdNumber")).toBe(forms.china.fields.chinaIdNumber);
});

test("已保存的声明不会自动勾选，提交时才随内容送出", async () => {
  const saved = draftOf("elsewhere");
  const { app, server } = start({ ...saved, fields: { ...saved.fields, declaration: "true" } });
  expect(app.value("declaration")).toBe("");
  expect(app.unsaved()).toBe(false);
  expect(app.review()).toEqual(["declaration"]);
  app.write("declaration", "true");
  expect(app.unsaved()).toBe(false);
  expect(await app.submit(account)).toBe("changed");
  expect(server.submitted).toHaveLength(1);
  expect(app.read()).toMatchObject({ type: undefined, draft: undefined, papers: [], uploads: [] });
});

test("保存结果未知时先原样重发同一请求，再保存之后的修改", async () => {
  const { app, gateway, server, saves } = start(draftOf("elsewhere"));
  app.write("city", "First");
  gateway.call.mockRejectedValueOnce(lost);
  await expect(app.save(account)).rejects.toBe(lost);
  app.write("city", "Second");
  await app.save(account);
  const [first, again, newer] = saves().map(([, input]) => input);
  expect(again).toEqual(first);
  expect(newer).toMatchObject({ baseRevision: "4", fields: { city: "Second" } });
  expect(server.draft?.revision).toBe("5");
});

test("上次其实已经保存时，重新读取即可认出，不当作别处的修改", async () => {
  const { app, server, gateway } = start(draftOf("elsewhere"));
  app.write("city", "First");
  gateway.call.mockRejectedValueOnce(lost);
  await expect(app.save(account)).rejects.toBe(lost);
  server.change({ city: "First" });
  app.write("city", "Second");
  await app.refresh(account);
  expect(app.read().conflict).toBeUndefined();
  expect(app.unsaved()).toBe(true);
  await app.save(account);
  expect(server.draft).toMatchObject({ revision: "5", fields: { city: "Second" } });
});

test("别处已更新时不覆盖任何一方，由客户选择", async () => {
  const { app, server, saves } = start(draftOf("elsewhere"));
  server.change({ city: "Elsewhere" });
  app.write("city", "Mine");
  await app.save(account);
  expect(app.read().conflict).toMatchObject({ fields: { city: "Elsewhere" } });
  expect(app.value("city")).toBe("Mine");
  expect(server.draft?.fields.city).toBe("Elsewhere");
  // Nothing goes out before the choice.
  await app.save(account);
  expect(await app.submit(account)).toBe("same");
  expect(saves()).toHaveLength(1);
  app.keep();
  expect(app.unsaved()).toBe(true);
  await app.save(account);
  expect(server.draft).toMatchObject({ revision: "5", fields: { city: "Mine" } });

  server.change({ city: "Again" });
  app.write("city", "Other");
  await app.save(account);
  const { epoch } = app.read();
  app.take();
  expect(app.value("city")).toBe("Again");
  expect(app.read().epoch).toBe(epoch + 1);
  expect(app.unsaved()).toBe(false);
  // Without a question there is nothing to choose.
  app.take();
  app.keep();
  expect(app.value("city")).toBe("Again");
});

test("别处保存的内容与本页相同则直接沿用新版本", async () => {
  const { app, server } = start(draftOf("elsewhere"));
  app.write("city", "Same");
  server.change({ city: "Same" });
  await app.save(account);
  expect(app.read()).toMatchObject({ conflict: undefined, draft: { revision: "4" } });
  expect(app.unsaved()).toBe(false);
});

test("本页没有修改时沿用别处的新内容，但须重新声明才能提交", async () => {
  const { app, server, saves } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  server.change({ city: "Elsewhere", declaration: "true" });
  expect(await app.submit(account)).toBe("same");
  // Nor is what somebody declared there taken back unasked.
  expect(saves()).toHaveLength(1);
  expect(server.submitted).toHaveLength(0);
  expect(app.value("city")).toBe("Elsewhere");
  expect(app.read().flaws).toEqual(["declaration"]);
});

test("晚到的旧草稿不倒退，草稿不在了也不丢本页内容", () => {
  const draft = draftOf("elsewhere");
  const { app } = start({ ...draft, revision: "10" });
  app.accept({ ...draft, revision: "9", fields: { city: "Old" } });
  expect(app.value("city")).toBe("Sample City");
  app.accept({ ...draft, revision: "10", attachments: [] });
  expect(app.read().papers).toEqual([]);
  app.accept(undefined);
  expect(app.value("city")).toBe("Sample City");
  expect(app.read().draft).toBeUndefined();
  expect(app.unsaved()).toBe(true);
});

test("填写要求换了版本或草稿找不到，只请客户刷新，不再发送", async () => {
  const draft = draftOf("elsewhere");
  const newer = start(draft);
  newer.server.change({}, { schemaVersion: kycFields.version + 1 });
  newer.app.write("city", "Mine");
  await newer.app.save(account);
  expect(newer.app.read().outdated).toBe(true);
  await newer.app.save(account);
  expect(newer.saves()).toHaveLength(1);

  const gone = start(draft);
  gone.server.draft = undefined;
  gone.app.write("city", "Mine");
  await gone.app.save(account);
  expect(gone.app.read().outdated).toBe(true);
  expect(gone.app.value("city")).toBe("Mine");

  const broken = start(draft);
  broken.server.change({});
  broken.app.write("city", "Mine");
  broken.gateway.call
    .mockRejectedValueOnce(new WalletFailure("KYC_STALE"))
    .mockRejectedValueOnce(lost);
  await expect(broken.app.save(account)).rejects.toBe(lost);
  expect(broken.app.read().outdated).toBe(false);
});

test("草稿里过长的项目不送出，服务端指出的项目一并标出", async () => {
  const { app, gateway, saves } = start(draftOf("elsewhere"));
  app.write("street", long);
  await app.save(account);
  expect(app.read()).toMatchObject({ flaws: ["street"], attempt: 1 });
  expect(saves()).toHaveLength(0);
  // What is put right is no longer marked, and nothing new is.
  app.write("city", "");
  expect(app.read().flaws).toEqual(["street"]);
  app.write("street", "1 Sample Road");
  expect(app.read().flaws).toEqual([]);
  app.write("city", "Mine");
  gateway.call.mockRejectedValueOnce(new WalletFailure("INVALID_REQUEST", undefined, ["city"]));
  await expect(app.save(account)).rejects.toMatchObject({ code: "INVALID_REQUEST" });
  expect(app.read()).toMatchObject({ flaws: ["city"], attempt: 2 });
});

test("别处不断保存时停下来说明，不无限重试", async () => {
  const { app, gateway } = start(draftOf("elsewhere"));
  app.write("city", "Mine");
  app.write("declaration", "true");
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  let revision = 4;
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name === "saveKycDraft") throw new WalletFailure("KYC_STALE");
    if (name !== "readKycDraft") return call(name, ...rest);
    revision += 1;
    const draft = draftOf("elsewhere", { revision: String(revision) });
    return { ...draft, fields: { ...draft.fields, city: "Mine" } };
  });
  await expect(app.submit(account)).rejects.toMatchObject({ code: "KYC_STALE" });
  expect(revision).toBe(9);
});

test("提交结果未知时同一版本沿用同一编号，改过内容才换编号", async () => {
  const { app, gateway, server } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  await app.save(account);
  const sent: { clientSubmissionId: string; revision: string }[] = [];
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation(async (name, input, by) => {
    if (name !== "submitKyc") return call(name, input, by);
    sent.push(input as (typeof sent)[number]);
    throw lost;
  });
  await expect(app.submit(account)).rejects.toBe(lost);
  await expect(app.submit(account)).rejects.toBe(lost);
  app.write("city", "Changed");
  await expect(app.submit(account)).rejects.toBe(lost);
  expect(sent[1]).toEqual(sent[0]);
  expect(sent[2]?.clientSubmissionId).not.toBe(sent[0]?.clientSubmissionId);
  // The same revision of another application is another submission as well.
  const applicationId = paperOf(901, "").attachmentId;
  server.draft = { ...draftOf("elsewhere"), ...server.draft, applicationId };
  app.accept(server.draft);
  await expect(app.submit(account)).rejects.toBe(lost);
  expect(sent[3]).toMatchObject({ revision: sent[2]?.revision });
  expect(sent[3]?.clientSubmissionId).not.toBe(sent[2]?.clientSubmissionId);
});

test("被拒后的新尝试换新编号，答复丢失时才沿用；没有核对到原请求的拒绝不算答复", async () => {
  const { app, gateway } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  await app.save(account);
  const sent: string[] = [];
  const answers: Error[] = [
    new WalletFailure("ATTACHMENT_PENDING"),
    new WalletFailure("RATE_LIMITED"),
    new WalletFailure("RESULT_UNKNOWN"),
    new WalletFailure("RATE_LIMITED"),
    new WalletFailure("KYC_INCOMPLETE", undefined, ["city"]),
  ];
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name !== "submitKyc") return call(name, ...rest);
    sent.push((rest[0] as Input<"submitKyc">).clientSubmissionId);
    const answer = answers.shift();
    if (answer) throw answer;
    return call(name, ...rest);
  });
  for (let n = 0; n < 5; n += 1) await app.submit(account).catch(() => undefined);
  expect(await app.submit(account)).toBe("changed");
  const [pending, limited, open, again, refused, last] = sent;
  expect([again, refused]).toEqual([open, open]);
  expect(new Set([pending, limited, open, last]).size).toBe(4);
});

test("提交被拒时标出服务端指出的项目，版本已旧则重新读取", async () => {
  const { app, gateway, server } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  let refusal = new WalletFailure("KYC_INCOMPLETE", undefined, ["attachments.passport"]);
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name === "submitKyc") throw refusal;
    return call(name, ...rest);
  });
  await expect(app.submit(account)).rejects.toMatchObject({ code: "KYC_INCOMPLETE" });
  expect(app.read().flaws).toEqual(["attachments.passport"]);
  refusal = new WalletFailure("KYC_STALE");
  gateway.call.mockImplementationOnce(async () => {
    server.change({ city: "Elsewhere" });
    throw refusal;
  });
  expect(await app.submit(account)).toBe("same");
  expect(app.value("city")).toBe("Elsewhere");
});

test("附件仍在检查时服务端不收，只说明，不当作要更正的项目；检查有了结果再提交", async () => {
  const draft = draftOf("elsewhere");
  const papers = draft.attachments.map((paper) => ({ ...paper, scanStatus: "QUARANTINED" }));
  const { app, server, gateway } = start({ ...draft, attachments: papers });
  app.write("declaration", "true");
  expect(await app.submit(account)).toBe("same");
  expect(server.submitted).toHaveLength(0);
  expect(app.read()).toMatchObject({ scanning: true, flaws: [] });
  // One of them is harmful, which this page did not know yet.
  const [first, ...rest] = papers.map((paper) => ({ ...paper, scanStatus: "CLEAN" }));
  const harmful = { ...paperOf(1, "passport"), scanStatus: "REJECTED" };
  server.draft = { ...(server.draft ?? draft), attachments: [harmful, ...rest] };
  const refusal = new WalletFailure("KYC_INCOMPLETE", undefined, ["attachments.passport"]);
  gateway.call.mockRejectedValueOnce(refusal);
  await expect(app.submit(account)).rejects.toBe(refusal);
  expect(app.read()).toMatchObject({ scanning: false, flaws: ["attachments.passport"] });
  expect(app.read().papers).toContainEqual(harmful);
  // Known now, so it is not asked again.
  expect(await app.submit(account)).toBe("same");
  expect(app.read()).toMatchObject({ flaws: ["attachments.passport"] });
  server.draft = { ...server.draft, attachments: [first ?? harmful, ...rest] };
  await app.refresh(account);
  expect(await app.submit(account)).toBe("changed");
});

/** Saved with its declaration, before the questions changed. */
function older() {
  const draft = draftOf("elsewhere");
  const all = start({ ...draft, fields: { ...draft.fields, declaration: "true" } });
  all.server.savedFor = kycFields.version - 1;
  all.app.write("declaration", "true");
  return all;
}
test("填写要求换版后，旧草稿重新保存一次但不带声明，客户重新勾选后才提交", async () => {
  const { app, server, saves } = older();
  const { epoch } = app.read();
  expect(await app.submit(account)).toBe("same");
  expect(server.submitted).toHaveLength(0);
  expect(saves()).toHaveLength(1);
  expect(server.savedFor).toBe(kycFields.version);
  expect(server.draft?.fields).toEqual(draftOf("elsewhere").fields);
  expect(app.value("declaration")).toBe("");
  expect(app.read()).toMatchObject({ renewed: true, flaws: ["declaration"], submitting: false });
  expect(app.read().epoch).toBeGreaterThan(epoch);
  // Pressing again declares nothing.
  expect(await app.submit(account)).toBe("same");
  expect(server.submitted).toHaveLength(0);
  app.write("declaration", "true");
  expect(await app.submit(account)).toBe("changed");
  expect(server.submitted).toHaveLength(1);
  expect(server.draft?.fields).toHaveProperty("declaration", "true");
});

test("换版后的重新保存结果未知时，也不替客户声明", async () => {
  const { app, server, gateway, saves } = older();
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation(async (name, ...rest) => {
    const answer = await call(name, ...rest);
    if (name === "saveKycDraft" && saves().length === 1) throw lost;
    return answer;
  });
  await expect(app.submit(account)).rejects.toBe(lost);
  expect(app.read()).toMatchObject({ renewed: true, submitting: false });
  expect(app.review()).toEqual(["declaration"]);
  app.write("declaration", "true");
  expect(server.submitted).toHaveLength(0);
  expect(await app.submit(account)).toBe("changed");
  // The open save as it was, and then what the customer has declared since.
  expect(
    saves().map(([, input]) => "declaration" in (input as Input<"saveKycDraft">).fields),
  ).toEqual([false, false, true]);
});

test("提交被拒后的读取与重新保存晚到时，下一位客户的页面不受影响", async () => {
  for (const [name, code] of [
    ["readKycDraft", "KYC_STALE"],
    ["readKycDraft", "KYC_INCOMPLETE"],
    ["saveKycDraft", "KYC_STALE"],
  ] as const) {
    const { app, server, gateway } = older();
    const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
    gateway.call.mockImplementation(async (asked, ...rest) => {
      if (asked === "submitKyc" && code === "KYC_INCOMPLETE")
        throw new WalletFailure(code, undefined, ["city"]);
      const answer = await call(asked, ...rest);
      if (asked !== name) return answer;
      app.own("U0002");
      app.choose("BUSINESS");
      return answer;
    });
    await expect(app.submit(account)).rejects.toMatchObject({ code });
    expect(server.submitted).toHaveLength(0);
    expect(app.read()).toMatchObject({ type: "BUSINESS", flaws: [], draft: undefined });
    expect(app.read()).toMatchObject({ renewed: false, submitting: false });
  }
});

test("提交前的保存晚到时，不拿下一位客户的内容去保存、检查或提交", async () => {
  // The change of customer meets every step between the answer and the submission.
  for (let steps = 0; steps < 8; steps += 1) {
    const { app, server, gateway, saves } = start(draftOf("elsewhere"));
    app.write("city", "Mine");
    app.write("declaration", "true");
    const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
    let switched = Promise.resolve();
    gateway.call.mockImplementation(async (asked, ...rest) => {
      const answer = await call(asked, ...rest);
      if (asked === "saveKycDraft")
        switched = (async () => {
          for (let i = 0; i < steps; i += 1) await undefined;
          app.own("U0002");
          app.choose("BUSINESS");
        })();
      return answer;
    });
    await app.submit(account);
    await switched;
    await flush();
    const sent = gateway.call.mock.calls.filter(([name]) => name === "submitKyc");
    // It may have left before the change, but never with what came after it.
    for (const [, input] of sent) expect(input).toMatchObject({ revision: "4" });
    expect(saves(), `${steps}`).toHaveLength(1);
    expect(server.draft?.fields.city).toBe("Mine");
    expect(app.read(), `${steps}`).toMatchObject({ type: "BUSINESS", flaws: [], draft: undefined });
    expect(app.content()?.owners).toHaveLength(1);
  }
});

test("换了客户后才得知草稿已不存在，不影响下一位客户的页面", async () => {
  const { app, gateway } = start(draftOf("elsewhere"));
  app.write("city", "Mine");
  gateway.call.mockImplementation(async (name) => {
    if (name === "saveKycDraft") throw new WalletFailure("KYC_STALE");
    app.own("U0002");
    throw new WalletFailure("NOT_FOUND");
  });
  await expect(app.save(account)).rejects.toMatchObject({ code: "NOT_FOUND" });
  expect(app.read().outdated).toBe(false);
});

test("提交因版本已旧被拒而内容其实相同时，如实说明没有提交", async () => {
  const { app, gateway, server } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  await app.save(account);
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name === "submitKyc") server.change({});
    return call(name, ...rest);
  });
  await expect(app.submit(account)).rejects.toMatchObject({ code: "KYC_STALE" });
  expect(server.submitted).toHaveLength(0);
});

test("提交途中两边都改了则给出选择，其余没有项目名的拒绝照实说明", async () => {
  const { app, gateway, server } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  await app.save(account);
  const refusal = new WalletFailure("RATE_LIMITED");
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  let refuse = () => {
    throw refusal;
  };
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name === "submitKyc") refuse();
    return call(name, ...rest);
  });
  await expect(app.submit(account)).rejects.toBe(refusal);
  expect(app.read()).toMatchObject({ flaws: [], conflict: undefined });
  refuse = () => {
    server.change({ city: "Elsewhere" });
    app.write("city", "Mine");
    return undefined as never;
  };
  expect(await app.submit(account)).toBe("same");
  expect(app.read()).toMatchObject({ flaws: [], conflict: { fields: { city: "Elsewhere" } } });
});

test("提交途中退出登录，答复与重新读取都不再落到本页", async () => {
  const { app, gateway } = start(draftOf("elsewhere"));
  app.write("declaration", "true");
  await app.save(account);
  gateway.call.mockImplementationOnce(async () => {
    app.clear();
    throw new WalletFailure("KYC_INCOMPLETE", undefined, ["city"]);
  });
  // The save comes first, because the declaration is part of it.
  await expect(app.submit(account)).rejects.toMatchObject({ code: "KYC_INCOMPLETE" });
  expect(app.read()).toMatchObject({ flaws: [], type: undefined });
  app.accept(draftOf("elsewhere"));
  const reading = app.refresh(account);
  app.clear();
  await reading;
  expect(app.read()).toMatchObject({ draft: undefined, type: undefined });
  app.accept(draftOf("elsewhere"));
  app.write("declaration", "true");
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation(async (name, ...rest) => {
    if (name !== "submitKyc") return call(name, ...rest);
    app.clear();
    throw new WalletFailure("KYC_INCOMPLETE", undefined, ["city"]);
  });
  const reads = () => gateway.call.mock.calls.filter(([name]) => name === "readKycDraft").length;
  const before = reads();
  await expect(app.submit(account)).rejects.toMatchObject({ code: "KYC_INCOMPLETE" });
  expect(app.read().flaws).toEqual([]);
  // The session is over, so nothing is asked with it any more.
  expect(reads()).toBe(before);
});

test("文件先在本机检查类型、空文件和大小，不合格的不发送", async () => {
  const { app, gateway, pump } = start(draftOf("elsewhere"));
  const { maxBytes } = kycFields.upload;
  for (const [file, code] of [
    [image("a.gif", "image/gif"), "ATTACHMENT_INVALID"],
    [image("a.png", "image/png", 0), "ATTACHMENT_INVALID"],
    [image("a.png", "image/png", maxBytes + 1), "ATTACHMENT_TOO_LARGE"],
  ] as const) {
    app.attach("passport", "", file);
    expect(app.read().uploads).toMatchObject([{ state: "failed", issue: { code } }]);
    await pump();
  }
  expect(gateway.upload).not.toHaveBeenCalled();
  expect(app.unsaved()).toBe(true);
  app.discard(app.read().uploads[0] as Upload);
  expect(app.unsaved()).toBe(false);
  app.attach("passport", "", image("a.png", "image/png", maxBytes));
  await pump();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
});

test("附件一次只传一份，完成后替换同一位置的旧文件", async () => {
  const { app, gateway, pump } = start(draftOf("elsewhere"));
  app.attach("passport", "", image());
  app.attach("wealthProof", "", image());
  await pump();
  expect(app.read().uploads.map((row) => row.state)).toEqual(["waiting"]);
  await flush();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
  await pump();
  await flush();
  expect(gateway.upload).toHaveBeenCalledTimes(2);
  const { papers, uploads } = app.read();
  expect(uploads).toEqual([]);
  expect(papers).toHaveLength(4);
  expect(papers.filter((paper) => paper.scanStatus === "QUARANTINED")).toHaveLength(2);
});

test("上一份还在传时，下一份等着", async () => {
  const { app, gateway, pump } = start(draftOf("elsewhere"));
  gateway.upload.mockReturnValueOnce(new Promise(() => undefined));
  app.attach("passport", "", image());
  await pump();
  expect(app.read().uploads).toMatchObject([{ state: "sending" }]);
  app.attach("wealthProof", "", image());
  await pump();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
  // Whoever signs out ends it, and nothing of it is left.
  const signal = gateway.upload.mock.calls[0]?.[3];
  app.clear();
  expect(signal?.aborted).toBe(true);
  expect(app.read()).toMatchObject({ uploads: [], papers: [], type: undefined });
});

test("传输中断按同一编号重传，登录失效则重新核对会话", async () => {
  const { app, gateway, check, pump } = start(draftOf("elsewhere"));
  gateway.upload.mockRejectedValueOnce(lost);
  app.attach("passport", "", image());
  await pump();
  await flush();
  const [failed] = app.read().uploads;
  expect(failed).toMatchObject({ state: "failed", issue: { kind: "unknown" } });
  // It does not start again on its own.
  await pump();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
  app.retry(failed as Upload);
  expect(app.read().uploads[0]).not.toHaveProperty("issue");
  await pump();
  await flush();
  const [first, second] = gateway.upload.mock.calls.map(([purpose]) => purpose.attachmentId);
  expect(second).toBe(first);
  expect(app.read().uploads).toEqual([]);
  expect(check).not.toHaveBeenCalled();
  gateway.upload.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  app.attach("passport", "", image());
  await pump();
  await flush();
  expect(check).toHaveBeenCalledTimes(1);
  // Another file for the same place is another document.
  app.attach("passport", "", image());
  expect(app.read().uploads).toHaveLength(1);
  expect(app.read().uploads[0]?.attachmentId).not.toBe(first);
});

test("服务端存不下时同一编号逐次多等，名额已满则照它给的时刻", async () => {
  const { app, gateway, pump } = start(draftOf("elsewhere"));
  vi.spyOn(gateway, "now").mockReturnValue(1000000);
  const waits: unknown[] = [];
  app.attach("passport", "", image());
  const full = new WalletFailure("UNAVAILABLE", new Date(1010000).toISOString());
  const broken = new WalletFailure("UNAVAILABLE");
  for (const answer of [broken, broken, broken, full, broken, ...Array(8).fill(broken)]) {
    gateway.upload.mockRejectedValueOnce(answer);
    await pump();
    await flush();
    const [row] = app.read().uploads as [Upload];
    waits.push([row.issue?.kind === "refused" && (row.issue.until ?? 0) - 1000000, row.faults]);
    app.retry(row);
  }
  expect(waits.slice(0, 5)).toEqual([
    [5000, 1],
    [10000, 2],
    [20000, 3],
    [10000, 0],
    [5000, 1],
  ]);
  expect(waits.at(-1)).toEqual([320000, 9]);
  expect(new Set(gateway.upload.mock.calls.map(([purpose]) => purpose.attachmentId)).size).toBe(1);
});

test("离线时不尝试上传，全部标为可重传", async () => {
  const { app, gateway, pump } = start(draftOf("elsewhere"));
  app.attach("passport", "", image());
  app.attach("wealthProof", "", image());
  vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  await pump();
  expect(app.read().uploads.map((row) => row.issue)).toEqual([
    { kind: "offline" },
    { kind: "offline" },
  ]);
  expect(gateway.upload).not.toHaveBeenCalled();
});

test("附件所属的草稿或名单还没保存时先保存，保存不了则说明", async () => {
  const { app, gateway, server, pump } = start();
  app.choose("BUSINESS");
  const ownerId = app.addOwner();
  expect(app.read().forms.BUSINESS.owners).toHaveLength(2);
  app.attach("ownerId", ownerId, image());
  await pump();
  expect(server.draft?.owners.map((owner) => owner.ownerId)).toContain(ownerId);
  await pump();
  await flush();
  expect(gateway.upload.mock.calls[0]?.[0]).toMatchObject({ slot: "ownerId", ownerId });
  const added = app.addOwner();
  app.attach("ownerId", added, image());
  app.write(`owners.${added}.name`, long);
  await pump();
  expect(app.read().uploads).toMatchObject([{ issue: { code: "INVALID_REQUEST" } }]);
  expect(app.read().flaws).toEqual([`owners.${added}.name`]);
  app.write(`owners.${added}.name`, "Third");
  app.retry(app.read().uploads[0] as Upload);
  gateway.call.mockRejectedValueOnce(lost);
  await pump();
  expect(app.read().uploads).toMatchObject([{ issue: { kind: "unknown" } }]);
  // A conflict is a question of its own. The file waits for the answer.
  app.retry(app.read().uploads[0] as Upload);
  server.change({ companyName: "Elsewhere" });
  await pump();
  expect(app.read().conflict).toBeDefined();
  expect(app.read().uploads).toMatchObject([{ state: "waiting" }]);
  await pump();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
});

test("不再需要的位置连同未传的文件一起移除，已在传的让它传完", async () => {
  const { app, gateway, pump } = start(draftOf("company"));
  const [first, second] = app.read().forms.BUSINESS.owners.map((owner) => owner.ownerId) as [
    string,
    string,
  ];
  let refuse: (reason: unknown) => void = () => undefined;
  gateway.upload.mockReturnValueOnce(new Promise((_, reject) => (refuse = reject)));
  app.attach("ownerId", second, image());
  await pump();
  app.attach("ownerId", first, image());
  expect(app.read().uploads).toHaveLength(2);
  app.dropOwner(second);
  // Its own failure removes it, because nobody asks for it any more.
  expect(app.read().uploads).toHaveLength(2);
  refuse(new WalletFailure("CONFLICT"));
  await flush();
  expect(app.read().uploads.map((row) => row.ownerId)).toEqual([first]);
  app.choose("INDIVIDUAL");
  expect(app.read().uploads).toEqual([]);
  expect(app.read().forms.BUSINESS.owners).toHaveLength(1);
});

test("名单条目按编号读写，不同类型的内容分开保留", () => {
  const { app } = start();
  expect(app.addOwner()).toMatch(/^[0-9a-f-]{36}$/);
  app.choose("BUSINESS");
  const ownerId = app.addOwner();
  app.write(`owners.${ownerId}.name`, "Second");
  app.write("companyName", "Sample Inc");
  expect(app.value(`owners.${ownerId}.name`)).toBe("Second");
  expect(app.value("owners.nobody.name")).toBe("");
  app.choose("INDIVIDUAL");
  expect(app.read().forms.INDIVIDUAL.owners).toEqual([]);
  expect(app.value("companyName")).toBe("");
  app.choose("BUSINESS");
  expect(app.value("companyName")).toBe("Sample Inc");
  expect(app.read().forms.BUSINESS.owners).toHaveLength(2);
});

test("删除已不在的附件算作完成，其他拒绝如实报告", async () => {
  const { app, gateway } = start(draftOf("elsewhere"));
  const [paper] = app.read().papers;
  if (!paper) throw new Error("no paper");
  gateway.call.mockRejectedValueOnce(new WalletFailure("CONFLICT"));
  await expect(app.remove(paper, account)).rejects.toMatchObject({ code: "CONFLICT" });
  expect(app.read().papers).toContain(paper);
  await app.remove(paper, account);
  expect(app.read().papers).not.toContain(paper);
  await app.remove(paper, account);
  expect(app.read().papers).toHaveLength(3);
});

test("换了客户即清空，同一客户不受影响；晚到的答复不落到下一位", async () => {
  const { app, gateway, pump, saves } = start(draftOf("elsewhere"));
  app.own(account.uid);
  expect(app.value("city")).toBe("Sample City");
  let answer: (value: never) => void = () => undefined;
  gateway.upload.mockReturnValueOnce(new Promise((done) => (answer = done)));
  app.attach("passport", "", image());
  await pump();
  let save: (value: never) => void = () => undefined;
  gateway.call.mockReturnValueOnce(new Promise((done) => (save = done)));
  app.write("city", "Mine");
  const saving = app.save(account);
  app.own("U0002");
  app.choose("INDIVIDUAL");
  answer(paperOf(1, "passport") as never);
  save(draftOf("elsewhere") as never);
  await saving;
  await flush();
  expect(saves()).toHaveLength(1);
  expect(app.read()).toMatchObject({ draft: undefined, papers: [], uploads: [] });
  expect(app.content()?.fields).toEqual({});
  // Nor do late failures.
  let refuse: (reason: unknown) => void = () => undefined;
  gateway.upload.mockReturnValueOnce(new Promise((_, reject) => (refuse = reject)));
  app.accept(draftOf("elsewhere"));
  app.attach("passport", "", image());
  await pump();
  app.write("city", "Mine");
  gateway.call.mockRejectedValueOnce(new WalletFailure("KYC_STALE"));
  const failing = app.save(account);
  app.own(undefined);
  refuse(lost);
  await expect(failing).rejects.toMatchObject({ code: "KYC_STALE" });
  await flush();
  expect(app.read().uploads).toEqual([]);
});

test("文件选择框打开期间换了客户，选中的文件不再使用", () => {
  const { app } = start(draftOf("elsewhere"));
  const inputs: HTMLInputElement[] = [];
  vi.spyOn(HTMLInputElement.prototype, "click").mockImplementation(function (this: never) {
    inputs.push(this);
  });
  app.pick("passport", "");
  const [input] = inputs as [HTMLInputElement];
  expect(input).toMatchObject({ type: "file", accept: "image/jpeg,image/png,application/pdf" });
  input.dispatchEvent(new Event("change"));
  expect(app.read().uploads).toEqual([]);
  Object.defineProperty(input, "files", { value: [image()] });
  input.dispatchEvent(new Event("change"));
  expect(app.read().uploads).toMatchObject([{ slot: "passport", state: "waiting" }]);
  app.clear();
  input.dispatchEvent(new Event("change"));
  expect(app.read().uploads).toEqual([]);
});

test("填写内容、证件号和文件不进入本机存储、地址、日志", async () => {
  const written = [
    vi.spyOn(Storage.prototype, "setItem"),
    ...(["log", "info", "warn", "error", "debug"] as const).map((name) => vi.spyOn(console, name)),
  ];
  const { app, pump } = start(draftOf("america"));
  app.write("ssn", "987-65-4320");
  app.attach("passport", "", image("987-65-4320.png"));
  await app.save(account);
  await pump();
  await flush();
  for (const spy of written) expect(spy).not.toHaveBeenCalled();
  expect(window.location.href).not.toContain("987");
});
