import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { PendingWrite } from "../../src/live/Remote";
import { WalletCase } from "../../src/live/WalletCase";
import { button, click, desk, enter, first, reply, reviewer, sample, serve } from "../walletSample";

const box = () => within(screen.getByRole("region", { name: "作出决定" }));
type Row = Record<string, unknown>;
async function open(row: Row = {}, principal = "compliance-b", from: Row = sample.application) {
  const full = { ...from, applicationId: first, uid: "SYNTHETICUID0001", ...row };
  const client = serve(reviewer(principal), {
    [`GET /wallet/applications/${first}`]: () => reply(full),
  });
  const place = desk(client);
  const view = render(<WalletCase id={first} desk={place} back={vi.fn()} />);
  await screen.findByText("SYNTHETICUID0001");
  return { ...view, submit: place.submit };
}
const [waiting, refused] = sample.suspended.reviews;
const suspended = (row: Row = {}, principal?: string) => open(row, principal, sample.suspended);

test("通过初审须逐项确认清单并填依据，核对页列明后才提交", async () => {
  const { submit } = await open();
  click("通过初审");
  expect(button("通过初审")).toHaveAttribute("aria-pressed", "true");
  expect(box().getByText(/核对清单（第 1 版，待合规确认）/)).toBeVisible();
  expect(box().queryByLabelText(/原因代码/)).toBeNull();
  enter("决定的依据编号", "CASE-8");
  const boxes = box().getAllByRole("checkbox");
  for (const item of boxes) {
    expect(button("下一步：核对通过初审")).toBeDisabled();
    fireEvent.click(item);
  }
  expect(button("下一步：核对通过初审")).toBeEnabled();
  fireEvent.click(boxes[1] as HTMLElement);
  expect(button("下一步：核对通过初审")).toBeDisabled();
  fireEvent.submit(button("下一步：核对通过初审").closest("form") as HTMLFormElement);
  expect(screen.queryByText(/请核对/)).toBeNull();
  fireEvent.click(boxes[1] as HTMLElement);
  enter(/内部备注/, " 资料一致 ");
  click("下一步：核对通过初审");
  expect(screen.getByRole("heading", { name: "请核对：通过初审" })).toHaveFocus();
  expect(box().getByText("第 1 版，已逐项确认 5 项")).toBeVisible();
  expect(box().getByText("资料一致")).toBeVisible();
  expect(submit).not.toHaveBeenCalled();
  click("确认通过初审");
  const { operationId: _, checklist, ...rest } = sample.approval;
  const [command, number] = submit.mock.calls[0] ?? [];
  expect(command).toEqual({
    kind: "wallet-decide",
    applicationId: first,
    input: { ...rest, note: "资料一致", checklist: expect.arrayContaining(checklist) },
  });
  expect(command.input.checklist).toHaveLength(5);
  expect(number).toMatch(/^[0-9a-f-]{36}$/);
  expect(box().getByText(number)).toBeVisible();
});

test("拒绝须写原因代码、依据与给客户的说明，返回修改保留内容并换新操作号", async () => {
  const { submit } = await open();
  click("拒绝申请");
  enter("查看的依据编号", "CASE-8");
  // The one number serves both, and either place may change it.
  expect(screen.getByLabelText("决定的依据编号")).toHaveValue("CASE-8");
  enter(/原因代码/, "document_blurred");
  expect(screen.getByLabelText(/原因代码/)).toHaveValue("DOCUMENT_BLURRED");
  expect(button("下一步：核对拒绝申请")).toBeDisabled();
  enter(/给客户的说明/, "证件照片不清晰，请重新上传。");
  click("下一步：核对拒绝申请");
  expect(box().getByText("未填写")).toBeVisible();
  const before = box().getByText(/^[0-9a-f-]{36}$/).textContent;
  click("返回修改");
  expect(button("下一步：核对拒绝申请")).toHaveFocus();
  expect(screen.getByLabelText(/给客户的说明/)).toHaveValue("证件照片不清晰，请重新上传。");
  enter(/内部备注/, "护照照片边缘缺失");
  click("下一步：核对拒绝申请");
  click("确认拒绝申请");
  const { operationId: _, ...input } = sample.decision;
  expect(submit).toHaveBeenCalledExactlyOnceWith(
    { kind: "wallet-decide", applicationId: first, input },
    expect.not.stringMatching(String(before)),
  );
});

test("换一项决定从空白表单开始，前一项填写的内容不带过去", async () => {
  await open();
  click("拒绝申请");
  enter(/原因代码/, "DOCUMENT_BLURRED");
  enter(/内部备注/, "只属于拒绝");
  click("通过初审");
  expect(screen.getByLabelText(/内部备注/)).toHaveValue("");
  click("拒绝申请");
  expect(screen.getByLabelText(/原因代码/)).toHaveValue("");
});

test.each([
  ["SUSPEND", "暂停账户", "ACTIVE", /恢复须两人复核/],
  ["SUSPEND", "暂停账户", "VA_OPENED", /转为「开通待人工处理」.*不能恢复/],
  ["CLOSE", "终止开户", "ACTIVE", /没有未决请求/],
  ["RETRY", "重新送核", "PROVISIONING_REVIEW", /不会产生第二份申请/],
] as const)("%s 写明后果，填原因与依据后提交", async (action, name, status, text) => {
  const { submit } = await open({ status, group: "OTHER", actions: [action] });
  click(name);
  expect(box().getByText(text)).toBeVisible();
  expect(box().queryByLabelText(/给客户的说明/)).toBeNull();
  enter(/原因代码/, "MANUAL_CHECK");
  enter("决定的依据编号", "CASE-3");
  click(`下一步：核对${name}`);
  click(`确认${name}`);
  expect(submit.mock.calls[0]?.[0].input).toMatchObject({
    action,
    consent: "",
    pairId: "",
    reasonCode: "MANUAL_CHECK",
    reference: "CASE-3",
    checklist: [],
    checklistVersion: "",
  });
});

test("第一位发起恢复须写内部备注，提交的内容不带复核单号", async () => {
  const { submit } = await suspended({ reviews: [refused] });
  click("恢复账户");
  expect(box().getByText(/需要两位合规人员先后同意/)).toBeVisible();
  enter(/原因代码/, "CHECK_CLEARED");
  enter("决定的依据编号", "CASE-7");
  expect(button("下一步：核对恢复账户")).toBeDisabled();
  enter("内部备注（必填）", "核查已完成");
  click("下一步：核对恢复账户");
  click("确认恢复账户");
  const { operationId: _, ...input } = sample.proposal;
  expect(submit.mock.calls[0]?.[0].input).toEqual(input);
});

test("第二位看不到第一位的理由，明确选择同意或不同意后才能提交", async () => {
  const { submit } = await suspended();
  expect(box().getByText(/由 compliance-a 于/)).toBeVisible();
  expect(box().getByText(/理由在您决定之后才显示/)).toBeVisible();
  // There is only the sheet that waits. A second one would be refused.
  expect(screen.queryByRole("button", { name: "恢复账户" })).toBeNull();
  click("办理这张复核单");
  enter(/原因代码/, "CHECK_CLEARED");
  enter("决定的依据编号", "CASE-7");
  enter("内部备注（必填）", "复核一致");
  expect(button(/^下一步/)).toBeDisabled();
  fireEvent.click(box().getByLabelText("同意"));
  click("下一步：核对同意恢复账户");
  expect(box().getByText("wallet-resume-1")).toBeVisible();
  click("确认同意恢复账户");
  const { operationId: _, ...input } = sample.consent;
  expect(submit.mock.calls[0]?.[0].input).toEqual(input);
  click("返回修改");
  fireEvent.click(box().getByLabelText("不同意"));
  click("下一步：核对不同意恢复账户");
  click("确认不同意恢复账户");
  expect(submit.mock.calls[1]?.[0].input).toMatchObject({ consent: "REFUSE" });
});

test("第一位只能撤回自己的复核单，没有同意的选项", async () => {
  const { submit } = await suspended({}, "compliance-a");
  expect(box().getByText(/由 您 于/)).toBeVisible();
  expect(box().getByText(/同一人不能作第二位/)).toBeVisible();
  click("撤回这张复核单");
  expect(box().queryByRole("radio")).toBeNull();
  enter(/原因代码/, "WRONG_CUSTOMER");
  enter("决定的依据编号", "CASE-7");
  enter("内部备注（必填）", "发起有误");
  click("下一步：核对撤回复核单");
  click("确认撤回复核单");
  expect(submit.mock.calls[0]?.[0].input).toMatchObject({
    consent: "REFUSE",
    pairId: waiting?.pairId,
  });
});

test("有复核单等待时仍可办理其他决定，不能办理时不给按钮", async () => {
  const { unmount } = await suspended({ actions: ["CLOSE", "RESUME"] });
  click("终止开户");
  enter(/原因代码/, "CUSTOMER_LEFT");
  expect(box().queryByRole("radio")).toBeNull();
  expect(button("办理这张复核单")).toHaveAttribute("aria-pressed", "false");
  unmount();
  await suspended({ actions: [] });
  expect(screen.queryByRole("button", { name: /复核单/ })).toBeNull();
  expect(box().getByText(/「已暂停」的申请现在没有您可以作出的决定/)).toBeVisible();
});

test("机构结论矛盾时写明原因，第二位只能不同意，第一位可以撤回", async () => {
  const locked = { actions: [], disputed: true };
  const reason = /结论互相矛盾，不能恢复账户/;
  const closing = async (name: string, principal?: string) => {
    const { submit, unmount } = await suspended(locked, principal);
    expect(box().getByText(reason)).toBeVisible();
    expect(box().queryByText(/现在没有您可以作出的决定/)).toBeNull();
    click(principal ? "撤回这张复核单" : "办理这张复核单");
    expect(box().queryByRole("radio")).toBeNull();
    enter(/原因代码/, "PROVIDER_CONFLICT");
    enter("决定的依据编号", "CASE-7");
    enter("内部备注（必填）", "机构结论矛盾");
    click(`下一步：核对${name}`);
    click(`确认${name}`);
    expect(submit.mock.calls[0]?.[0].input).toMatchObject({
      action: "RESUME",
      consent: "REFUSE",
      pairId: waiting?.pairId,
    });
    unmount();
  };
  await closing("不同意恢复账户");
  await closing("撤回复核单", "compliance-a");
  // Without a review there is only the reason.
  await suspended({ ...locked, reviews: [refused] });
  expect(box().getByText(reason)).toBeVisible();
  expect(box().queryByRole("button")).toBeNull();
});

test("刷新后已不可选的决定作废，填写的内容不能提交", async () => {
  const rows = [sample.application, { ...sample.application, actions: ["REJECT"] }];
  const client = serve(reviewer(), {
    [`GET /wallet/applications/${first}`]: () => reply(rows.shift()),
  });
  render(<WalletCase id={first} desk={desk(client)} back={vi.fn()} />);
  fireEvent.click(await screen.findByRole("button", { name: "通过初审" }));
  expect(button("下一步：核对通过初审")).toBeVisible();
  click("刷新");
  await waitFor(() => expect(button("刷新")).toHaveAttribute("aria-disabled", "false"));
  expect(screen.queryByRole("button", { name: /通过初审/ })).toBeNull();
  expect(button("拒绝申请")).toHaveAttribute("aria-pressed", "false");
});

test("原操作待核实时只能查阅，没有任何决定按钮", async () => {
  const client = serve(reviewer(), {
    [`GET /wallet/applications/${first}`]: () => reply(sample.application),
  });
  render(
    <PendingWrite value={true}>
      <WalletCase id={first} desk={desk(client)} back={vi.fn()} />
    </PendingWrite>,
  );
  expect(await screen.findByText("原申请待核实，暂时只能查阅。")).toBeVisible();
  expect(screen.queryByRole("button", { name: /通过初审|拒绝申请/ })).toBeNull();
});

test("进度、处理记录与复核单逐项显示，最终拒绝与未送核写明", async () => {
  const [submitted, decided] = sample.suspended.events;
  const [step] = sample.suspended.steps;
  const { unmount } = await suspended({
    finalRefusal: true,
    released: true,
    events: [
      { ...submitted, customerReason: "请补交地址证明" },
      { ...decided, checklistVersion: "1", checklist: ["fundsPlausible"] },
    ],
    steps: [
      step,
      {
        ...step,
        step: "OTHER_STEP",
        status: "UNKNOWN",
        applicant: "",
        errorCode: "TIMEOUT",
        sentAt: null,
        nextAt: "2026-12-20T09:00:00.000Z",
      },
    ],
    reviews: [
      waiting,
      refused,
      { ...refused, pairId: "wallet-resume-w", decidedBy: refused?.proposedBy },
      {
        ...refused,
        pairId: "wallet-resume-x",
        state: "EXPIRED",
        decidedBy: "system:expired",
        decisionCode: "",
        decisionReference: "",
      },
    ],
  });
  for (const text of [
    "已允许重新申请",
    /通道已断开（UNCONFIGURED），检测于/,
    "送交身份核验",
    "OTHER_STEP",
    "TIMEOUT",
    "尚未取得",
    "尚未发送",
    "客户看到的说明：请补交地址证明",
    /原因 SANCTIONS_CHECK 依据 CASE-7 清单第 1 版，确认 1 项 有内部备注/,
    /第二位 系统，决定于/,
    /恢复账户 已撤回/,
    /发起人撤回 compliance-b，决定于/,
    /第二位 compliance-a，决定于 .*，原因 MORE_EVIDENCE，依据 CASE-7/,
  ])
    expect(screen.getByText(text)).toBeVisible();
  unmount();
  await open({ finalRefusal: true });
  expect(screen.getByText("身份核验已作最终拒绝")).toBeVisible();
  expect(screen.getByText("尚未送核。")).toBeVisible();
});
