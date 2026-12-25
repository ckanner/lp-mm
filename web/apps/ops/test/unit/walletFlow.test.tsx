import { pending } from "@lpmm/session/pending";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import Operations from "../../src/live/Operations";
import { transactions } from "../../src/live/transactions";
import {
  givenUp,
  notFound,
  prepareWallet,
  verifyWallet,
  type WalletCommand,
  walletRefusal,
} from "../../src/live/walletWrites";
import {
  button,
  click,
  enter,
  first,
  lost,
  problem,
  type Routes,
  reads,
  receipt,
  reply,
  reviewer,
  sample,
  sent,
  serve,
} from "../walletSample";

const me = "compliance-b",
  list = "GET /wallet/customers",
  detail = `GET /wallet/applications/${first}`,
  target = `/wallet/applications/${first}/decisions`;
afterEach(() => {
  sessionStorage.clear();
  localStorage.clear();
});
const { operationId: _, ...input } = sample.decision;
const reject: WalletCommand = { kind: "wallet-decide", applicationId: first, input } as never;
const { operationId: __, ...consent } = sample.agreement;
const agree: WalletCommand = { kind: "wallet-recover", recoveryId: lost, input: consent } as never;
const { operationId: ___, ...proposal } = sample.proposal;
const resume: WalletCommand = {
  kind: "wallet-decide",
  applicationId: first,
  input: proposal,
} as never;

/** Goes through the pages up to the last button, and presses it. */
async function decide(routes: Routes) {
  const client = serve(reviewer(me), {
    [list]: () => reply(sample.customers),
    [detail]: () => reply(sample.application),
    ...routes,
  });
  const view = render(<Operations access={client} />);
  fireEvent.click(await screen.findByRole("button", { name: `打开申请 ${first}` }));
  fireEvent.click(await screen.findByRole("button", { name: "拒绝申请" }));
  enter(/原因代码/, "DOCUMENT_BLURRED");
  enter("决定的依据编号", "CASE-8");
  enter(/给客户的说明/, "证件照片不清晰，请重新上传。");
  click("下一步：核对拒绝申请");
  click("确认拒绝申请");
  return { client, ...view };
}
const accepted = (body: Record<string, string>) =>
  reply(receipt(String(body["operationId"]), me, {}));

test("决定生效后回到同一份申请并显示结果与操作号，返回时重读名单", async () => {
  const { client } = await decide({ [`POST ${target}`]: accepted });
  expect(screen.getByRole("status")).toHaveTextContent("正在核查操作回执");
  const notice = await screen.findByText(/已拒绝申请。申请状态为「初审未通过」/);
  const [body] = sent(client, target);
  expect(notice).toHaveTextContent(body.operationId);
  expect(screen.getByRole("heading", { name: `申请 ${first}` })).toBeVisible();
  expect(body).toMatchObject({ action: "REJECT", expectedVersion: "1", version: "2" });
  click("返回名单");
  expect(await screen.findByText("J*** R***")).toBeVisible();
  expect(screen.queryByText(/已拒绝申请/)).toBeNull();
  expect(pending(client.profile, "operations").read()).toBeUndefined();
});

test("提交中没有第二个提交入口，连点只发送一次", async () => {
  let answer = (_: ReturnType<typeof reply>) => {};
  const { client } = await decide({
    [`POST ${target}`]: () =>
      new Promise((done) => {
        answer = done;
      }),
  });
  expect(screen.queryByRole("button")).toBeNull();
  await waitFor(() => expect(sent(client, target)).toHaveLength(1));
  await act(async () => answer(accepted(sent(client, target)[0])));
  expect(await screen.findByText(/已拒绝申请/)).toBeVisible();
  expect(sent(client, target)).toHaveLength(1);
});

test("结果不明时保留原操作号，重新提交内容与编号完全相同", async () => {
  let turn = 0;
  const { client } = await decide({
    [`POST ${target}`]: (body) => {
      if (!turn++) throw new Error("断线");
      return accepted(body);
    },
  });
  expect(await screen.findByRole("heading", { name: "操作结果待核实" })).toBeVisible();
  const [body] = sent(client, target);
  expect(screen.getByText(new RegExp(`原操作号.*${body.operationId}`))).toBeVisible();
  // Only the number is stored. The reason and the customer are not.
  const stored = JSON.stringify({ ...sessionStorage });
  expect(stored).toContain(body.operationId);
  for (const text of [first, "CASE-8", "DOCUMENT_BLURRED", "证件照片"])
    expect(stored).not.toContain(text);
  click("用原操作号重新提交");
  expect(await screen.findByText(/已拒绝申请/)).toBeVisible();
  expect(sent(client, target)).toEqual([body, body]);
  expect(screen.queryByText("操作结果待核实")).toBeNull();
});

test("待核实期间可查阅名单，但不能作其他决定", async () => {
  await decide({ [`POST ${target}`]: () => problem(500, "INTERNAL") });
  await screen.findByText("操作结果待核实");
  click("钱包客户");
  fireEvent.click(await screen.findByRole("button", { name: `打开申请 ${first}` }));
  expect(await screen.findByText("原申请待核实，暂时只能查阅。")).toBeVisible();
  expect(screen.queryByRole("button", { name: "通过初审" })).toBeNull();
});

type Client = Awaited<ReturnType<typeof decide>>["client"];
/** From now on the server gives this answer when it is asked about that number. */
function looksUp(client: Client, answer: (id: string) => ReturnType<typeof reply>) {
  const usual = client.request.getMockImplementation();
  client.request.mockImplementation(async (path, options) => {
    const [, id] = /^\/operations\/(.+)$/.exec(path) ?? [];
    return id ? answer(id) : (usual?.(path, options) as never);
  });
}
const cutOff = () => {
  throw new Error("断线");
};

test("查询原操作：已生效时采用原结果", async () => {
  const { client } = await decide({ [`POST ${target}`]: cutOff });
  await screen.findByText("操作结果待核实");
  looksUp(client, (id) => reply(receipt(id, me, {})));
  click("查询原操作");
  expect(await screen.findByText(/已拒绝申请/)).toBeVisible();
  expect(await screen.findByRole("heading", { name: `申请 ${first}` })).toBeVisible();
  expect(sent(client, target)).toHaveLength(1);
  expect(sessionStorage).toHaveLength(0);
});

test("查无此号时保留原操作号并写明仍可能生效，仍可用原号重新提交", async () => {
  let turn = 0;
  const { client } = await decide({
    [`POST ${target}`]: (body) => (turn++ ? accepted(body) : cutOff()),
  });
  await screen.findByText("操作结果待核实");
  const [body] = sent(client, target);
  // Nobody can give up what the server has not been asked about.
  expect(screen.queryByRole("button", { name: "放弃这次操作" })).toBeNull();
  looksUp(client, () => problem(404, "NOT_FOUND"));
  click("查询原操作");
  expect(await screen.findByText(notFound)).toBeVisible();
  expect(notFound).toBe("暂未查到，先前请求仍可能生效，请刷新核对。");
  expect(screen.queryByText(/未生效/)).toBeNull();
  expect(screen.getByText(new RegExp(`原操作号.*${body.operationId}`))).toBeVisible();
  expect(pending(client.profile, "operations").read()?.operationId).toBe(body.operationId);
  expect(button("放弃这次操作")).toBeVisible();
  click("用原操作号重新提交");
  expect(await screen.findByText(/已拒绝申请/)).toBeVisible();
  expect(sent(client, target)).toEqual([body, body]);
  expect(sessionStorage).toHaveLength(0);
});

test("404 的错误码不是查无此号时不提供放弃", async () => {
  const { client } = await decide({ [`POST ${target}`]: cutOff });
  await screen.findByText("操作结果待核实");
  looksUp(client, () => problem(404, "NO_ROUTE"));
  click("查询原操作");
  expect(await screen.findByText("操作结果待核实")).toBeVisible();
  expect(screen.queryByText(notFound)).toBeNull();
  expect(screen.queryByRole("button", { name: "放弃这次操作" })).toBeNull();
  expect(sessionStorage).not.toHaveLength(0);
});

test("放弃后重读申请，晚到的原请求生效时显示其结果", async () => {
  let read = 0,
    arrived = false;
  const { client } = await decide({
    [`POST ${target}`]: cutOff,
    [detail]: () => {
      read += 1;
      return reply(
        arrived
          ? { ...sample.application, revision: "2", status: "REJECTED_INTERNAL", actions: [] }
          : sample.application,
      );
    },
  });
  await screen.findByText("操作结果待核实");
  looksUp(client, () => problem(404, "NOT_FOUND"));
  click("查询原操作");
  await screen.findByText(notFound);
  // The same application is on the page while nobody knows, and gets out of date there.
  click("钱包客户");
  fireEvent.click(await screen.findByRole("button", { name: `打开申请 ${first}` }));
  await screen.findByText("原申请待核实，暂时只能查阅。");
  const before = read;
  arrived = true;
  click("放弃这次操作");
  const notice = await screen.findByText(new RegExp(givenUp));
  expect(notice).toHaveAttribute("data-warn", "true");
  expect(notice).toHaveTextContent(sent(client, target)[0].operationId);
  expect(await screen.findByText("初审未通过")).toBeVisible();
  expect(read).toBe(before + 1);
  expect(screen.queryByText("操作结果待核实")).toBeNull();
  expect(sent(client, target)).toHaveLength(1);
  expect(sessionStorage).toHaveLength(0);
});

test("刷新页面后查无此号，也须由人放弃，放弃后回到名单", async () => {
  const { unmount } = await decide({ [`POST ${target}`]: cutOff });
  await screen.findByText("操作结果待核实");
  unmount();
  const client = serve(reviewer(me), {
    [list]: () => reply(sample.customers),
    [detail]: () => reply(sample.application),
  });
  looksUp(client, () => problem(404, "NOT_FOUND"));
  render(<Operations access={client} />);
  fireEvent.click(await screen.findByRole("button", { name: "查询原操作" }));
  await screen.findByText(notFound);
  // The page no longer knows which application it was. One that is open is out of date too.
  click("钱包客户");
  fireEvent.click(await screen.findByRole("button", { name: `打开申请 ${first}` }));
  await screen.findByText("原申请待核实，暂时只能查阅。");
  expect(reads(client, "/wallet/customers")).toBe(1);
  click("放弃这次操作");
  expect(await screen.findByText(new RegExp(givenUp))).toBeVisible();
  expect(await screen.findByText("J*** R***")).toBeVisible();
  expect(screen.queryByRole("heading", { name: `申请 ${first}` })).toBeNull();
  expect(reads(client, "/wallet/customers")).toBe(2);
  expect(sessionStorage).toHaveLength(0);
});

test("恢复申请：放弃后按最新同意情况另行决定，旧状态的同意被拒并重读", async () => {
  const item = `/wallet/recoveries/${lost}`;
  let row: object = { revision: "1", agreedBy: "", agreedAt: null };
  const answers = [
    cutOff,
    () => problem(409, "RECOVERY_STALE"),
    (body: Record<string, string>) =>
      reply(
        receipt(String(body["operationId"]), me, {
          ...sample.agreed.audit,
          resourceId: lost,
          operationId: String(body["operationId"]),
          actor: me,
        }),
      ),
  ];
  const client = serve(reviewer(me), {
    [list]: () => reply(sample.customers),
    "GET /wallet/recoveries": () => reply(sample.recoveries),
    [`GET ${item}`]: () =>
      reply({
        ...sample.recovery,
        actions: ["AGREE", "REFUSE"],
        blocked: "",
        unseen: [],
        ...row,
      }),
    [`POST ${item}/decisions`]: (body) => answers.shift()?.(body),
  });
  looksUp(client, () => problem(404, "NOT_FOUND"));
  const consents = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "同意恢复" }));
    enter("内部理由（必填）", "证件与开户资料一致");
    click("下一步：核对同意恢复");
    click("确认同意恢复");
  };
  render(<Operations access={client} />);
  await screen.findByText("J*** R***");
  click("恢复申请");
  fireEvent.click(await screen.findByRole("button", { name: `打开恢复申请 ${lost}` }));
  await consents();
  fireEvent.click(await screen.findByRole("button", { name: "查询原操作" }));
  fireEvent.click(await screen.findByRole("button", { name: "放弃这次操作" }));
  // Nobody has agreed yet. Somebody else does so before this person decides again.
  expect(await screen.findByText(/目前还没有人同意/)).toBeVisible();
  row = {};
  await consents();
  expect(await screen.findByText(/同意情况已变化，本次没有提交/)).toBeVisible();
  expect(await screen.findByText(/已有一人同意，您再同意将立即生效/)).toBeVisible();
  await consents();
  expect(await screen.findByText(/已通过恢复申请/)).toBeVisible();
  const bodies = sent(client, `${item}/decisions`);
  expect(bodies.map((body) => body.expectedVersion)).toEqual(["1", "1", "2"]);
  expect(new Set(bodies.map((body) => body.operationId)).size).toBe(3);
});

test("刷新页面后只剩操作号，可以查询但不能凭空重发；换人登录看不到上一人的操作", async () => {
  const { unmount } = await decide({ [`POST ${target}`]: () => problem(500, "INTERNAL") });
  await screen.findByText("操作结果待核实");
  unmount();
  const again = serve(reviewer(me), {});
  const page = render(<Operations access={again} />);
  expect(await screen.findByText("操作结果待核实")).toBeVisible();
  expect(button("查询原操作")).toBeVisible();
  expect(screen.queryByRole("button", { name: "用原操作号重新提交" })).toBeNull();
  await expect(async () =>
    transactions(again, "operations").resend(new AbortController().signal),
  ).rejects.toThrow("原操作内容已不在本页");
  page.unmount();
  const other = serve(reviewer("compliance-c"), { [list]: () => reply(sample.customers) });
  render(<Operations access={other} />);
  expect(await screen.findByText("J*** R***")).toBeVisible();
  expect(screen.queryByText("操作结果待核实")).toBeNull();
});

test("刷新页面后凭操作号查到原结果，回到该申请，不认识的状态照原样标明", async () => {
  let id = "";
  const { unmount } = await decide({
    [`POST ${target}`]: (body) => {
      id = String(body["operationId"]);
      return problem(500, "INTERNAL");
    },
  });
  await screen.findByText("操作结果待核实");
  unmount();
  const client = serve(reviewer(me), { [detail]: () => reply(sample.application) });
  const usual = client.request.getMockImplementation();
  client.request.mockImplementation(async (path, options) =>
    path.includes(id)
      ? reply(receipt(id, me, { newValue: "LATER_STATE" }))
      : (usual?.(path, options) as never),
  );
  render(<Operations access={client} />);
  fireEvent.click(await screen.findByRole("button", { name: "查询原操作" }));
  expect(await screen.findByText(/已拒绝申请。申请状态为「LATER_STATE」/)).toBeVisible();
  expect(await screen.findByRole("heading", { name: `申请 ${first}` })).toBeVisible();
});

test.each([
  ["KYC_STALE", /按下方最新内容重新核对/],
  ["CONFLICT", /申请已由他人处理/],
  ["SECOND_REVIEW_PENDING", /请先处理那一张/],
  ["KYC_REVIEW_INCOMPLETE", /本次没有通过/],
  ["FIRST_REVIEW_LAPSED", /先对原复核单选「不同意」，再重新发起/],
  ["SAME_PERSON", /同一人不能再次同意/],
])("服务端答 %s 时说明去向，回到申请的最新内容，原编号作废", async (code, text) => {
  let read = 0;
  const { client } = await decide({
    [detail]: () => reply({ ...sample.application, revision: String(++read) }),
    [`POST ${target}`]: () => problem(409, code),
  });
  expect(await screen.findByText(text)).toBeVisible();
  await screen.findByRole("heading", { name: "作出决定" });
  expect(read).toBe(2);
  expect(sent(client, target)).toHaveLength(1);
  expect(sessionStorage).toHaveLength(0);
});

test("无权岗位没有入口，直接提交也不发请求；授权撤回后不能凭原号重发", async () => {
  const signal = new AbortController().signal;
  const outsider = reviewer(me, ["WALLET_CUSTOMER_READ"]);
  await expect(async () =>
    transactions(outsider, "operations").submit(reject, "N1", signal),
  ).rejects.toThrow();
  expect(outsider.request).not.toHaveBeenCalled();
  const client = reviewer(me);
  client.request.mockRejectedValueOnce(new Error("断线"));
  const service = transactions(client, "operations");
  expect((await service.submit(reject, "N1", signal)).kind).toBe("unknown");
  Object.assign(client.profile, { grants: [] });
  expect(() => service.resend(signal)).toThrow("缺少操作授权");
  expect(client.request).toHaveBeenCalledTimes(1);
});

test("收据逐类译成结果，编号、对象、人员或类别不符时不采用", () => {
  const read = (
    page: "walletCustomers" | "walletRecoveries",
    audit: Record<string, string>,
    status?: string,
    command?: WalletCommand,
  ) => verifyWallet(JSON.stringify(receipt("N1", me, audit as never, status)), page, command);
  const kyc = (act: string) => ({ kind: `WALLET_KYC_${act}`, resourceId: first });
  const recovery = (act: string) => ({
    kind: `WALLET_RECOVERY_${act}`,
    resourceId: lost,
    version: "",
  });
  expect(read("walletCustomers", kyc("REJECT"), undefined, reject)).toMatchObject({
    walletNote: "已拒绝申请。申请状态为「初审未通过」。",
    walletExpired: false,
  });
  const second = (status: string) => read("walletCustomers", kyc("RESUME"), status, resume);
  expect(second("SECOND_REVIEW_AWAITED").walletNote).toContain("等待另一位合规人员在七天内决定");
  expect(second("SECOND_REVIEW_REFUSED").walletNote).toContain("没有获得同意，复核单已关闭");
  expect(second("SECOND_REVIEW_EXPIRED")).toMatchObject({
    walletNote: expect.stringContaining("本次决定没有生效"),
    walletExpired: true,
  });
  const restore = (act: string, status?: string) =>
    read("walletRecoveries", recovery(act), status, act === "AGREE" ? agree : undefined);
  expect(restore("AGREE").walletNote).toBe("已通过恢复申请。");
  expect(restore("REFUSE").walletNote).toBe("已拒绝恢复申请。");
  expect(restore("AGREE", "SECOND_REVIEW_AWAITED").walletNote).toContain("等待另一位合规人员复核");
  for (const wrong of [
    () => read("walletCustomers", kyc("APPROVE"), undefined, reject),
    () => read("walletCustomers", { ...kyc("REJECT"), resourceId: "OTHER" }, undefined, reject),
    () => read("walletRecoveries", kyc("REJECT")),
    () => read("walletCustomers", recovery("AGREE")),
    () => read("walletCustomers", { ...kyc("REJECT"), kind: "WALLET_VIEW_FIELDS" }),
    () => read("walletRecoveries", recovery("REFUSE"), undefined, agree),
  ])
    expect(wrong).toThrow();
  expect(walletRefusal(409, "SOMETHING_NEW")).toBeUndefined();
  const elsewhere = { kind: "wallet-recover", recoveryId: "../x", input: consent } as never;
  expect(() => prepareWallet("N1", elsewhere)).toThrow();
});

test("复核期限已过的答复按未生效显示，恢复申请回到原申请", async () => {
  const item = `/wallet/recoveries/${lost}`;
  const client = serve(reviewer(me), {
    [list]: () => reply(sample.customers),
    "GET /wallet/recoveries": () => reply(sample.recoveries),
    [`GET ${item}`]: () =>
      reply({ ...sample.recovery, actions: ["AGREE", "REFUSE"], blocked: "", unseen: [] }),
    [`POST ${item}/decisions`]: (body) =>
      reply(
        receipt(
          String(body["operationId"]),
          me,
          {
            ...sample.expired.audit,
            resourceId: lost,
            operationId: String(body["operationId"]),
            actor: me,
          },
          "SECOND_REVIEW_EXPIRED",
        ),
      ),
  });
  render(<Operations access={client} />);
  await screen.findByText("J*** R***");
  click("恢复申请");
  fireEvent.click(await screen.findByRole("button", { name: `打开恢复申请 ${lost}` }));
  fireEvent.click(await screen.findByRole("button", { name: "同意恢复" }));
  enter("内部理由（必填）", "证件与开户资料一致");
  click("下一步：核对同意恢复");
  click("确认同意恢复");
  const notice = await screen.findByText(/复核期限已过，本次决定没有生效/);
  expect(notice).toHaveAttribute("data-warn", "true");
  expect(screen.getByRole("heading", { name: `恢复申请 ${lost}` })).toBeVisible();
});
