import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { expect, test } from "vitest";
import { PendingWrite } from "../../src/live/Remote";
import { WalletRecoveries } from "../../src/live/WalletRecoveries";
import { operator } from "../operator";
import {
  button,
  click,
  desk,
  enter,
  image,
  lost,
  paper,
  problem,
  proof,
  reader,
  reads,
  reply,
  reviewer,
  sample,
  sent,
  serve,
} from "../walletSample";

const list = "GET /wallet/recoveries",
  detail = `/wallet/recoveries/${lost}`;
const ready = { actions: ["AGREE", "REFUSE"], blocked: "", unseen: [] };
const decide = () => within(screen.getByRole("region", { name: "作出决定" }));

async function open(row: object = {}) {
  const client = serve(reviewer(), {
    [`GET ${detail}`]: () => reply({ ...sample.recovery, ...row }),
    "POST /wallet/attachment-views": (body) => image(String(body["page"]), "1"),
  });
  const place = desk(client, { target: lost });
  const view = render(<WalletRecoveries desk={place} />);
  await screen.findByText("SYNTHETICUID0001");
  return { ...view, client, place };
}

test("没有授权时说明原因且不发请求，只读岗位看得到列表但没有打开按钮", async () => {
  const nobody = operator({ grants: [] });
  const { unmount } = render(<WalletRecoveries desk={desk(nobody)} />);
  expect(screen.getByRole("alert")).toHaveTextContent("没有查看恢复申请的权限");
  expect(nobody.request).not.toHaveBeenCalled();
  unmount();
  const client = serve(reader(), { [list]: () => reply(sample.recoveries) });
  render(<WalletRecoveries desk={desk(client, { target: lost })} />);
  expect(await screen.findByText("待复核，已有一人同意")).toBeVisible();
  expect(screen.getByText(/需要钱包合规权限/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /打开恢复申请/ })).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(1);
});

test("列表区分到期与决定时间，状态不符的答复不采用，可打开申请再返回", async () => {
  const [one, two] = sample.recoveries.items;
  const items = [
    { ...one, agreed: false },
    { ...two, status: "REJECTED", decidedAt: "2026-12-11T03:00:00.000Z" },
  ];
  const client = serve(reviewer(), {
    [list]: (_, query) =>
      reply({ ...sample.recoveries, items: query.includes("kind") ? [two] : items }),
    [`GET ${detail}`]: () => reply(sample.recovery),
  });
  render(<WalletRecoveries desk={desk(client)} />);
  await screen.findByText("待复核");
  const rows = screen.getAllByRole("listitem").map((row) => row.textContent);
  expect(rows[0]).toContain("到期时间2026-12-27");
  expect(rows[1]).toContain("决定时间2026-12-11");
  click(`打开恢复申请 ${lost}`);
  expect(screen.getByRole("heading", { name: `恢复申请 ${lost}` })).toHaveFocus();
  await screen.findByRole("heading", { name: "作出决定" });
  click("返回名单");
  expect(button(`打开恢复申请 ${lost}`)).toHaveFocus();
  enter("类型", "LOST_TOTP");
  click("查询");
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
  click("清空筛选");
  await screen.findByText("待复核");
  enter("状态", "PENDING_REVIEW");
  click("查询");
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
});

test("列表为空时给出说明", async () => {
  const client = serve(reviewer(), { [list]: () => reply({ ...sample.recoveries, items: [] }) });
  render(<WalletRecoveries desk={desk(client)} />);
  expect(await screen.findByText(/当前条件下没有恢复申请/)).toBeVisible();
});

test("本次证件与开户证件并排，各自看完后重读，恢复申请的查看不带开户申请号", async () => {
  const { client, place } = await open();
  expect(
    screen.getByText(/取自申请 SYNTHETICAPPLICATION000001 第 2 版，状态「已开通」/),
  ).toBeVisible();
  expect(decide().getByText(/还有证件您没有看完每一页/)).toBeVisible();
  expect(screen.queryByRole("button", { name: "同意恢复" })).toBeNull();
  expect(screen.getByText("您还没有看完每一页")).toBeVisible();
  expect(screen.getByText("您已看完每一页")).toBeVisible();
  enter("查看的依据编号", "CASE-9");
  click("打开第 1 页，本次恢复提交的身份证明");
  await screen.findByAltText("本次恢复提交的身份证明，第 1 页，共 1 页");
  await waitFor(() => expect(reads(client, detail)).toBe(2));
  click("打开第 1 页，护照资料页");
  await screen.findByAltText("护照资料页，第 1 页，共 1 页");
  expect(sent(client, "/wallet/attachment-views")).toEqual([
    { ...sample.proofView, operationId: expect.any(String) },
    { ...sample.proofView, operationId: expect.any(String), attachmentId: paper },
  ]);
  expect(proof).not.toBe(paper);
  // It was opened from outside, so the list has not been read yet.
  click("返回名单");
  expect(place.open).toHaveBeenCalledExactlyOnceWith("walletRecoveries");
});

test("第二位同意须写理由并核对，第一位的理由此前不显示", async () => {
  const { place } = await open(ready);
  expect(screen.getByText("compliance-a")).toBeVisible();
  expect(screen.getByText(/第一位的理由在您决定之后才显示/)).toBeVisible();
  expect(screen.queryByText("同意理由")).toBeNull();
  expect(
    decide().getByText(/已有一人同意，您再同意将立即生效，客户可以重新绑定动态码。/),
  ).toBeVisible();
  expect(button("下一步：核对决定")).toBeDisabled();
  click("同意恢复");
  expect(button("下一步：核对同意恢复")).toBeDisabled();
  fireEvent.submit(button("下一步：核对同意恢复").closest("form") as HTMLFormElement);
  expect(screen.queryByText(/请核对/)).toBeNull();
  enter("内部理由（必填）", " 证件与开户资料一致 ");
  click("下一步：核对同意恢复");
  expect(screen.getByRole("heading", { name: "请核对：同意恢复" })).toHaveFocus();
  expect(decide().getByText("第二位复核人")).toBeVisible();
  expect(decide().getByText("已有一人同意，将立即生效")).toBeVisible();
  const before = decide().getByText(/^[0-9a-f-]{36}$/).textContent;
  click("返回修改");
  expect(button("下一步：核对同意恢复")).toHaveFocus();
  click("下一步：核对同意恢复");
  click("确认同意恢复");
  const { operationId: _, ...input } = sample.agreement;
  expect(place.submit).toHaveBeenCalledExactlyOnceWith(
    {
      kind: "wallet-recover",
      recoveryId: lost,
      input: { ...input, expectedVersion: sample.recovery.revision },
    },
    expect.not.stringMatching(String(before)),
  );
});

test("第一位同意写明还需另一位，拒绝则直接关闭", async () => {
  const { place } = await open({
    ...ready,
    revision: "3",
    agreedBy: "",
    agreedAt: null,
    agreementLapsed: true,
  });
  expect(screen.getByText("尚无")).toBeVisible();
  expect(screen.getByText(/先前的同意已失效/)).toBeVisible();
  expect(decide().getByText(/还需另一位在到期前同意才生效/)).toBeVisible();
  click("同意恢复");
  expect(decide().getByText(/如已有一人同意，本次同意不会受理/)).toBeVisible();
  enter("内部理由（必填）", "证件照片不清晰");
  click("下一步：核对同意恢复");
  expect(decide().getByText("目前无人同意，还需另一位同意")).toBeVisible();
  click("返回修改");
  click("拒绝恢复");
  // A refusal closes the request, whoever has agreed.
  expect(decide().queryByText(/不会受理/)).toBeNull();
  expect(decide().getByText(/^拒绝后申请关闭/)).toBeVisible();
  click("下一步：核对拒绝恢复");
  expect(decide().getByText("决定人")).toBeVisible();
  expect(decide().getByText("立即关闭申请")).toBeVisible();
  click("确认拒绝恢复");
  const { operationId: _, ...input } = sample.refusal;
  expect(place.submit.mock.calls[0]?.[0].input).toEqual({ ...input, expectedVersion: "3" });
});

test.each([
  ["CONFLICT", /登录资料已变化或账号已停用/],
  ["SAME_PERSON", /须由另一位合规人员复核/],
  ["ATTACHMENT_NOT_READY", /还没有通过安全检测/],
  ["NO_ENROLLED_DOCUMENT", /没有可比对的开户证件，不能同意/],
  ["PREVIEW_UNAVAILABLE", /暂时不能预览附件，不能同意/],
])("不能同意的原因 %s 有说明与去向，仍可拒绝", async (blocked, text) => {
  await open({ blocked, unseen: [], actions: ["REFUSE"] });
  expect(decide().getByText(text)).toBeVisible();
  expect(decide().queryByText(/您再同意/)).toBeNull();
  expect(screen.queryByRole("button", { name: "同意恢复" })).toBeNull();
  expect(button("拒绝恢复")).toBeEnabled();
});

test("重设资金密码生效后写明启用新密码，不提动态码", async () => {
  await open({
    ...ready,
    kind: "LOST_FUND_PASSWORD",
    applicationId: "",
    version: "",
    applicationStatus: "",
    enrolled: [],
    papers: [],
  });
  expect(decide().getByText(/将立即生效，客户提交的新资金密码随即启用。/)).toBeVisible();
});

test("重设资金密码不要求比对证件，已决定的申请显示两人与理由且不能再办", async () => {
  const { unmount } = await open({ ...sample.released, recoveryId: lost, uid: "SYNTHETICUID0001" });
  expect(screen.getByText(/重设资金密码不需要比对证件/)).toBeVisible();
  for (const text of ["compliance-a", "资料一致", "compliance-b", "复核一致"])
    expect(screen.getByText(text)).toBeVisible();
  expect(screen.queryByLabelText("查看的依据编号")).toBeNull();
  expect(screen.queryByRole("region", { name: "作出决定" })).toBeNull();
  unmount();
  await open({
    status: "EXPIRED",
    actions: [],
    blocked: "",
    applicationId: "",
    version: "",
    applicationStatus: "",
    enrolled: [],
    unseen: [],
    papers: [],
    decidedBy: "system:expired",
    decidedAt: "2026-12-27T03:00:00.000Z",
  });
  for (const text of ["系统", "未填写", "没有提交证件。", "没有可比对的开户证件。"])
    expect(screen.getByText(text)).toBeVisible();
  enter("查看的依据编号", "CASE-9");
  expect(screen.queryByRole("button", { name: /^打开/ })).toBeNull();
});

/** Gets as far as the last page before an agreement, and then reads the record again. */
async function agreeing(...answers: object[]) {
  const rows = [{ ...sample.recovery, ...ready }, ...answers];
  const client = serve(reviewer(), {
    [`GET ${detail}`]: () => {
      const row = rows.shift();
      return row && ("status" in row ? reply(row) : undefined);
    },
  });
  const place = desk(client, { target: lost });
  render(<WalletRecoveries desk={place} />);
  fireEvent.click(await screen.findByRole("button", { name: "同意恢复" }));
  enter("内部理由（必填）", "证件与开户资料一致");
  click("下一步：核对同意恢复");
  expect(button("确认同意恢复")).toBeVisible();
  click("刷新");
  await waitFor(() => expect(button("刷新")).toHaveAttribute("aria-disabled", "false"));
  expect(screen.queryByRole("button", { name: "确认同意恢复" })).toBeNull();
  return place;
}

test("刷新没有成功时停用决定，读到最新内容后才能再办", async () => {
  await agreeing({}, { ...sample.recovery, ...ready });
  expect(screen.getByRole("alert")).toHaveTextContent("请重新刷新后再作决定");
  expect(screen.queryByRole("region", { name: "作出决定" })).toBeNull();
  click("刷新");
  expect(await screen.findByRole("button", { name: "同意恢复" })).toBeVisible();
});

test("同意情况变化后，已填的决定作废，从空白表单按新情况开始", async () => {
  const place = await agreeing({
    ...sample.recovery,
    ...ready,
    revision: "3",
    agreedBy: "",
    agreedAt: null,
  });
  expect(screen.getByText("同意情况已变化，请重新核对。")).toHaveAttribute("role", "status");
  expect(screen.getByLabelText("内部理由（必填）")).toHaveValue("");
  expect(button("同意恢复")).toHaveAttribute("aria-pressed", "false");
  expect(decide().getByText(/目前还没有人同意/)).toBeVisible();
  expect(place.submit).not.toHaveBeenCalled();
});

test("比对的开户证件换版后，填到一半的决定作废，并说明换成了第几版", async () => {
  const place = await agreeing({ ...sample.recovery, ...ready, version: "3" });
  expect(screen.getByText("开户证件已更新为申请第 3 版，请重新核对。")).toBeVisible();
  expect(screen.getByLabelText("内部理由（必填）")).toHaveValue("");
  expect(place.submit).not.toHaveBeenCalled();
});

test("比对的开户证件换版后，已打开的图像清除，没有可比对的也说明", async () => {
  const rows = [
    {},
    { version: "3" },
    {
      applicationId: "",
      version: "",
      applicationStatus: "",
      enrolled: [],
      unseen: [],
      revision: "9",
    },
  ].map((row) => ({ ...sample.recovery, blocked: "CONFLICT", actions: ["REFUSE"], ...row }));
  const client = serve(reviewer(), {
    [`GET ${detail}`]: () => reply(rows.shift() ?? {}),
    "POST /wallet/attachment-views": (body) => image(String(body["page"]), "1"),
  });
  render(<WalletRecoveries desk={desk(client, { target: lost })} />);
  await screen.findByText("SYNTHETICUID0001");
  enter("查看的依据编号", "CASE-9");
  click("打开第 1 页，护照资料页");
  await screen.findByAltText("护照资料页，第 1 页，共 1 页");
  click("刷新");
  await screen.findByText("开户证件已更新为申请第 3 版，请重新核对。");
  expect(screen.queryByAltText("护照资料页，第 1 页，共 1 页")).toBeNull();
  click("刷新");
  expect(
    await screen.findByText("已没有可比对的开户证件，同意情况已变化，请重新核对。"),
  ).toBeVisible();
});

test("刷新后已不能同意时，正在核对的同意作废", async () => {
  const place = await agreeing({
    ...sample.recovery,
    actions: ["REFUSE"],
    blocked: "CONFLICT",
    unseen: [],
  });
  expect(screen.queryByRole("button", { name: "同意恢复" })).toBeNull();
  expect(button("下一步：核对决定")).toBeDisabled();
  expect(place.submit).not.toHaveBeenCalled();
});

test("本机不能预览时没有打开附件的按钮", async () => {
  await open({ preview: "UNAVAILABLE", blocked: "PREVIEW_UNAVAILABLE" });
  enter("查看的依据编号", "CASE-9");
  expect(screen.queryByRole("button", { name: /^打开/ })).toBeNull();
});

test("恢复申请不存在或读不到时有提示，原操作待核实时不能作决定", async () => {
  const answers = [problem(404, "NOT_FOUND"), reply({ ...sample.recovery, recoveryId: "OTHER" })];
  const client = serve(reviewer(), { [`GET ${detail}`]: () => answers.shift() });
  const { unmount } = render(<WalletRecoveries desk={desk(client, { target: lost })} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("没有找到这份恢复申请");
  click("刷新");
  await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("没有读到"));
  unmount();
  const held = serve(reviewer(), {
    [`GET ${detail}`]: () => reply({ ...sample.recovery, ...ready }),
  });
  render(
    <PendingWrite value={true}>
      <WalletRecoveries desk={desk(held, { target: lost })} />
    </PendingWrite>,
  );
  expect(await screen.findByText("原申请待核实，暂时只能查阅。")).toBeVisible();
  expect(screen.queryByRole("button", { name: "同意恢复" })).toBeNull();
});
