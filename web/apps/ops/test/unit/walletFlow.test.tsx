import { pending } from "@lpmm/session/pending";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import Operations from "../../src/live/Operations";
import { transactions } from "../../src/live/transactions";
import {
  neverArrived,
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

test("查询原操作：已生效时采用原结果，查无此号时放开并说明未生效", async () => {
  for (const found of [true, false]) {
    let id = "";
    const { client, unmount } = await decide({
      [`POST ${target}`]: (body) => {
        id = String(body["operationId"]);
        throw new Error("断线");
      },
    });
    await screen.findByText("操作结果待核实");
    const old = client.request.getMockImplementation();
    client.request.mockImplementation(async (path, options) =>
      path.includes(id)
        ? found
          ? reply(receipt(id, me, {}))
          : problem(404, "NOT_FOUND")
        : (old?.(path, options) as never),
    );
    click("查询原操作");
    expect(
      await screen.findByText(found ? /已拒绝申请/ : new RegExp(neverArrived.slice(0, 20))),
    ).toBeVisible();
    // Either way the page with that application is up again.
    expect(await screen.findByRole("heading", { name: `申请 ${first}` })).toBeVisible();
    expect(sent(client, target)).toHaveLength(1);
    expect(sessionStorage).toHaveLength(0);
    unmount();
  }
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
