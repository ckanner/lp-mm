import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { WalletCase } from "../../src/live/WalletCase";
import { lookTime } from "../../src/live/walletLooks";
import {
  button,
  click,
  desk,
  enter,
  first,
  image,
  leave,
  paper,
  plainFields,
  problem,
  proof,
  type Routes,
  reads,
  receipt,
  reply,
  reviewer,
  sample,
  second,
  sent,
  serve,
} from "../walletSample";

const detail = `/wallet/applications/${first}`,
  fieldPath = "/wallet/field-views",
  pagePath = "/wallet/attachment-views";
const secret = [
  { field: "firstName", value: "SYNTHETIC" },
  { field: "lastName", value: "PERSON" },
];
afterEach(() => {
  leave(false);
  vi.useRealTimers();
  sessionStorage.clear();
  localStorage.clear();
});
async function open(routes: Routes = {}, row: object = {}, principal = "compliance-b") {
  const client = serve(reviewer(principal), {
    [`GET ${detail}`]: () => reply({ ...sample.application, ...row }),
    ...routes,
  });
  const view = render(<WalletCase id={first} desk={desk(client)} back={vi.fn()} />);
  await screen.findByText("SYNTHETICUID0001");
  return { client, ...view };
}
const cite = () => enter("查看的依据编号", "CASE-8");
const nameGroup = () => within(screen.getByRole("region", { name: "姓名与出生信息" }));
const paperBox = () => within(screen.getByRole("region", { name: "护照资料页" }));
const shownFields = (body: Record<string, string>) => plainFields(body, "compliance-b", secret);
const page = (pages = "3", plain = "false") => ({
  [`POST ${pagePath}`]: (body: Record<string, string>) => image(String(body["page"]), pages, plain),
});

test("没有依据编号时不能查看原文与附件，填写后按组打开并可隐藏", async () => {
  const { client } = await open({ [`POST ${fieldPath}`]: shownFields });
  expect(button("查看原文，姓名与出生信息")).toBeDisabled();
  expect(screen.queryByRole("button", { name: "打开第 1 页，护照资料页" })).toBeNull();
  enter("查看的依据编号", "工单 8");
  expect(button("查看原文，姓名与出生信息")).toBeDisabled();
  cite();
  expect(nameGroup().getByText("J***")).toBeVisible();
  // What is not a secret has no button of its own.
  expect(screen.queryByRole("button", { name: /原文，基本资料/ })).toBeNull();
  click("查看原文，姓名与出生信息");
  expect(await nameGroup().findByText("SYNTHETIC")).toBeVisible();
  expect(nameGroup().queryByText("J***")).toBeNull();
  expect(nameGroup().getByRole("status")).toHaveTextContent("两分钟后自动清除");
  expect(sent(client, fieldPath)).toEqual([
    {
      operationId: expect.stringMatching(/^[0-9a-f-]{36}$/),
      applicationId: first,
      version: "2",
      ownerId: "",
      section: "NAME",
      reference: "CASE-8",
    },
  ]);
  click("隐藏原文，姓名与出生信息");
  expect(nameGroup().getByText("J***")).toBeVisible();
  expect(screen.queryByText("SYNTHETIC")).toBeNull();
  expect(sent(client, fieldPath)).toHaveLength(1);
});

test("附件逐页打开，可放大与翻页，到头时不再请求", async () => {
  const { client, container } = await open(page());
  cite();
  click("打开第 1 页，护照资料页");
  expect(await screen.findByAltText("护照资料页，第 1 页，共 3 页")).toHaveAttribute(
    "src",
    image("1").body,
  );
  expect(button("上一页，护照资料页")).toHaveAttribute("aria-disabled", "true");
  click("上一页，护照资料页");
  // The sheet scrolls, enlarged or not, so the keyboard has to reach it.
  const sheet = screen.getByRole("region", { name: "护照资料页第 1 页图像" });
  expect(sheet).toHaveAttribute("tabindex", "0");
  click("放大，护照资料页");
  expect(container.querySelector(".wallet-page")).toHaveAttribute("data-large", "true");
  expect(sheet).toHaveAttribute("tabindex", "0");
  click("缩小，护照资料页");
  for (const number of ["2", "3"]) {
    click("下一页，护照资料页");
    await screen.findByAltText(`护照资料页，第 ${number} 页，共 3 页`);
  }
  click("下一页，护照资料页");
  click("上一页，护照资料页");
  await screen.findByAltText("护照资料页，第 2 页，共 3 页");
  expect(sent(client, pagePath).map((body) => body.page)).toEqual(["1", "2", "3", "2"]);
  expect(new Set(sent(client, pagePath).map((body) => body.operationId)).size).toBe(4);
  expect(sent(client, pagePath)[0]).toMatchObject({
    applicationId: first,
    version: "2",
    recoveryId: "",
    attachmentId: paper,
    reference: "CASE-8",
  });
  click("隐藏第 2 页，护照资料页");
  expect(screen.queryByRole("img")).toBeNull();
  // The next look starts where the last one ended.
  expect(button("打开第 2 页，护照资料页")).toHaveTextContent("打开第 2 页");
});

test("没看完时每看一页都重读申请，是否看完以服务端结论为准", async () => {
  let seen = false;
  const { client } = await open({
    [`GET ${detail}`]: () =>
      reply({
        ...sample.application,
        actions: seen ? ["APPROVE", "REJECT"] : ["REJECT"],
        unseen: seen ? [] : [paper],
      }),
    [`POST ${pagePath}`]: (body) => {
      if (body["page"] === "2") seen = true;
      return image(String(body["page"]), "3");
    },
  });
  cite();
  expect(paperBox().getByText("您还没有看完每一页")).toBeVisible();
  expect(screen.getByText(/还有 1 份附件您没有看完每一页/)).toBeVisible();
  click("打开第 1 页，护照资料页");
  await screen.findByAltText("护照资料页，第 1 页，共 3 页");
  await waitFor(() => expect(reads(client, detail)).toBe(2));
  expect(screen.queryByRole("button", { name: "通过初审" })).toBeNull();
  // The third page was seen another day. This page does not know that, and the server does.
  click("下一页，护照资料页");
  await screen.findByRole("button", { name: "通过初审" });
  // The page that is being looked at stays while the record is read again.
  expect(screen.getByAltText("护照资料页，第 2 页，共 3 页")).toBeVisible();
  expect(paperBox().getByText("您已看完每一页")).toBeVisible();
  expect(reads(client, detail)).toBe(3);
  click("下一页，护照资料页");
  await screen.findByAltText("护照资料页，第 3 页，共 3 页");
  expect(reads(client, detail)).toBe(3);
});

/** The next version of the application, once `turn` says so. Its revision is the same. */
const versions = (turn: () => boolean, row: object = {}) => ({
  [`GET ${detail}`]: () => {
    const next = turn();
    const fields = sample.application.fields.map((item) =>
      next && item.field === "firstName" ? { ...item, value: "K***" } : item,
    );
    const events = sample.application.events.map((item) => ({ ...item, hasNote: true }));
    const number = next ? "3" : "2";
    return reply({
      ...sample.application,
      ...row,
      version: number,
      latestVersion: number,
      fields,
      events,
    });
  },
});

test("换版后已打开、待重试和填到一半的内容全部作废，并说明已是第几版", async () => {
  let next = false;
  const { client } = await open({
    ...versions(() => next),
    ...page(),
    [`POST ${fieldPath}`]: (body) =>
      body["section"] === "DOCUMENT"
        ? problem(500, "INTERNAL")
        : body["section"] === "NOTES"
          ? plainFields(body, "compliance-b", [{ field: "EVENT:1", value: "SYNTHETIC NOTE" }])
          : shownFields(body),
  });
  cite();
  for (const name of [
    "查看原文，姓名与出生信息",
    "查看原文，证件号码",
    "查看内部备注",
    "打开第 1 页，护照资料页",
    "通过初审",
  ])
    click(name);
  await screen.findByText("SYNTHETIC");
  await screen.findByText("SYNTHETIC NOTE");
  await screen.findByRole("button", { name: "用原编号重试，证件号码" });
  await screen.findByRole("img");
  fireEvent.click(screen.getAllByRole("checkbox")[0] as HTMLElement);
  // The same version leaves everything where it is.
  button("刷新").focus();
  click("刷新");
  await waitFor(() => expect(reads(client, detail)).toBe(2));
  await waitFor(() => expect(button("刷新")).toHaveAttribute("aria-disabled", "false"));
  expect(screen.getByText("SYNTHETIC")).toBeVisible();
  expect(screen.getAllByRole("checkbox")[0]).toBeChecked();
  expect(screen.queryByText(/申请已更新/)).toBeNull();

  next = true;
  click("刷新");
  const told = await screen.findByText("申请已更新为第 3 版，请重新核对。");
  expect(told).toHaveAttribute("role", "status");
  expect(nameGroup().getByText("K***")).toBeVisible();
  expect(screen.queryByText(/SYNTHETIC$|SYNTHETIC NOTE/)).toBeNull();
  expect(screen.queryByRole("img")).toBeNull();
  expect(screen.queryByRole("button", { name: /^用原编号重试/ })).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
  // Whoever used the button at the top is still there.
  expect(button("刷新")).toHaveFocus();
  click("查看原文，姓名与出生信息");
  await screen.findByText("SYNTHETIC");
  expect(sent(client, fieldPath).at(-1)).toMatchObject({ version: "3", section: "NAME" });
  click("刷新");
  await waitFor(() => expect(button("刷新")).toHaveAttribute("aria-disabled", "false"));
  expect(screen.queryByText(/申请已更新/)).toBeNull();
});

test("看附件时申请换版，原按钮已不在，焦点移到申请标题", async () => {
  let looked = false;
  await open({
    ...versions(() => looked, { unseen: [paper], actions: ["REJECT"] }),
    [`POST ${pagePath}`]: (body) => {
      looked = true;
      return image(String(body["page"]), "3");
    },
  });
  cite();
  button("打开第 1 页，护照资料页").focus();
  click("打开第 1 页，护照资料页");
  await screen.findByText("申请已更新为第 3 版，请重新核对。");
  expect(screen.queryByRole("img")).toBeNull();
  // The focus follows right after the text is there.
  await waitFor(() => expect(screen.getByRole("heading", { name: `申请 ${first}` })).toHaveFocus());
});

test("清空依据编号后仍可隐藏已打开的原文和附件，不能再打开别的", async () => {
  const { client } = await open({ [`POST ${fieldPath}`]: shownFields, ...page() });
  cite();
  click("查看原文，姓名与出生信息");
  click("打开第 1 页，护照资料页");
  await screen.findByText("SYNTHETIC");
  await screen.findByRole("img");
  enter("查看的依据编号", "");
  expect(paperBox().queryByRole("button", { name: /^[上下]一页/ })).toBeNull();
  click("隐藏第 1 页，护照资料页");
  expect(screen.queryByRole("img")).toBeNull();
  expect(paperBox().queryByRole("button")).toBeNull();
  // The button has gone. Whoever uses the keyboard goes on from here.
  expect(screen.getByRole("heading", { name: "护照资料页" })).toHaveFocus();
  click("隐藏原文，姓名与出生信息");
  expect(screen.getByRole("heading", { name: "姓名与出生信息" })).toHaveFocus();
  expect(screen.queryByText("SYNTHETIC")).toBeNull();
  expect(button("查看原文，姓名与出生信息")).toBeDisabled();
  expect(sent(client, pagePath)).toHaveLength(1);
});

test("按钮的读屏名称以可见文字开头，并写明是哪一页、哪一份", async () => {
  await open({ [`POST ${fieldPath}`]: shownFields, ...page() });
  cite();
  const same = () => {
    const all = [...paperBox().getAllByRole("button"), ...nameGroup().getAllByRole("button")];
    for (const item of all)
      expect(item.getAttribute("aria-label")).toMatch(
        new RegExp(`^${item.textContent}，(?:护照资料页|姓名与出生信息)$`),
      );
    return all.map((item) => item.textContent);
  };
  expect(same()).toEqual(["打开第 1 页", "查看原文"]);
  click("查看原文，姓名与出生信息");
  click("打开第 1 页，护照资料页");
  await screen.findByText("SYNTHETIC");
  await screen.findByRole("img");
  expect(same()).toEqual(["隐藏第 1 页", "上一页", "下一页", "放大", "隐藏原文"]);
});

test("几乎同色的页面明显提示，不自动替人拒绝", async () => {
  await open(page("1", "true"));
  cite();
  click("打开第 1 页，护照资料页");
  expect(await screen.findByRole("alert")).toHaveTextContent("可能是空白页");
  expect(screen.getByRole("alert")).toHaveTextContent("有空白页就要求客户重新提交");
  expect(button("通过初审")).toBeEnabled();
});

test.each([
  ["切到后台", () => leave()],
  ["离开页面", () => fireEvent(window, new Event("pagehide"))],
  ["准备打印", () => fireEvent(window, new Event("beforeprint"))],
])("%s时立即清除已打开的原文与图像，并说明原因", async (_, go) => {
  const { client } = await open({ [`POST ${fieldPath}`]: shownFields, ...page() });
  cite();
  click("查看原文，姓名与出生信息");
  click("打开第 1 页，护照资料页");
  await screen.findByText("SYNTHETIC");
  await screen.findByRole("img");
  // Another window beside this one is needed to compare, and hides nothing.
  fireEvent.blur(window);
  leave(false);
  expect(screen.getByText("SYNTHETIC")).toBeVisible();
  act(go);
  expect(screen.queryByText("SYNTHETIC")).toBeNull();
  expect(screen.queryByRole("img")).toBeNull();
  expect(nameGroup().getByRole("status")).toHaveTextContent("内容已清除");
  expect(paperBox().getByRole("status")).toHaveTextContent("内容已清除");
  // Coming back does not bring it back, and in the background nothing is opened.
  click("查看原文，姓名与出生信息");
  expect(sent(client, fieldPath)).toHaveLength(document.hidden ? 1 : 2);
});

test("切到后台时未完成的查看作废，晚到的原文不显示", async () => {
  let answer = (_: ReturnType<typeof reply>) => {};
  let body: Record<string, string> = {};
  await open({
    [`POST ${fieldPath}`]: (input) => {
      body = input;
      return new Promise((done) => {
        answer = done;
      });
    },
  });
  cite();
  click("查看原文，姓名与出生信息");
  expect(nameGroup().getByRole("status")).toHaveTextContent("正在记录并打开原文");
  expect(button("查看原文，姓名与出生信息")).toHaveAttribute("aria-disabled", "true");
  act(() => leave());
  await act(async () => answer(shownFields(body)));
  expect(screen.queryByText("SYNTHETIC")).toBeNull();
  expect(nameGroup().getByRole("status")).toHaveTextContent("内容已清除");
});

test("离开时请求随之中止，中止不当作结果不明，也不改动已离开的页面", async () => {
  const signals: AbortSignal[] = [];
  const { client, unmount } = await open(page());
  const usual = client.request.getMockImplementation();
  client.request.mockImplementation((path, options) => {
    const signal = options?.signal;
    if (!signal || path === detail) return usual?.(path, options) as never;
    signals.push(signal);
    return new Promise((_, refuse) => {
      signal.addEventListener("abort", () => refuse(signal.reason));
    });
  });
  cite();
  click("查看原文，姓名与出生信息");
  await act(async () => leave());
  expect(nameGroup().getByRole("status")).toHaveTextContent("内容已清除");
  expect(button("查看原文，姓名与出生信息")).toHaveTextContent("查看原文");
  leave(false);
  click("打开第 1 页，护照资料页");
  // A page and the whole record are on their way when the page is left for good.
  client.request.mockImplementation((_, options) => {
    if (options?.signal) signals.push(options.signal);
    return new Promise((_, refuse) => {
      options?.signal?.addEventListener("abort", () => refuse(options.signal?.reason));
    });
  });
  click("刷新");
  unmount();
  await act(async () => {});
  expect(signals.map((signal) => signal.aborted)).toEqual([true, true, true]);
});

test("内部备注按同样方式查看，逐条对应处理记录与复核单", async () => {
  let turn = 0;
  const [, decided] = sample.suspended.events;
  const [, closed] = sample.suspended.reviews;
  const { client } = await open(
    {
      [`POST ${fieldPath}`]: (body) => {
        if (!turn++) throw new Error("断线");
        return plainFields(body, "compliance-b", [
          { field: "EVENT:8", value: "可疑来源" },
          { field: "REVIEW:wallet-resume-0:REASON", value: "第一位的备注" },
          { field: "REVIEW:wallet-resume-0:DECISION", value: "第二位的备注" },
        ]);
      },
    },
    { events: [{ ...decided, hasNote: false }], reviews: [closed] },
  );
  expect(button("查看内部备注")).toBeDisabled();
  cite();
  click("查看内部备注");
  expect(screen.getByText("正在记录并打开备注…")).toBeVisible();
  fireEvent.click(await screen.findByRole("button", { name: "用原编号重试备注" }));
  for (const text of ["可疑来源", "第一位的备注", "第二位的备注"])
    expect(await screen.findByText(text)).toBeVisible();
  const [before, after] = sent(client, fieldPath);
  expect(after).toEqual(before);
  expect(before).toMatchObject({ section: "NOTES", ownerId: "" });
  click("隐藏内部备注");
  expect(screen.queryByText("可疑来源")).toBeNull();
});

test("没有备注时不给查看按钮，未填写与不认识的名称照原样标明", async () => {
  const [one] = sample.application.papers;
  await open(
    {
      [`POST ${fieldPath}`]: () => problem(429, "VIEW_LIMITED"),
      [`POST ${pagePath}`]: () => new Promise(() => {}),
    },
    {
      userStatus: "LOCKED",
      fields: [
        { field: "gender", tier: "PII", section: "NAME", value: "MALE" },
        { field: "middleName", tier: "PII", section: "NAME", value: "" },
        { field: "newQuestion", tier: "PII", section: "LATER", value: "A***" },
      ],
      papers: [{ ...one, slot: "newPaper" }],
    },
  );
  expect(screen.queryByRole("button", { name: /内部备注/ })).toBeNull();
  for (const text of ["男", "未填写", "newQuestion", "LOCKED"])
    expect(screen.getByText(text)).toBeVisible();
  cite();
  click("查看原文，LATER");
  expect(await screen.findByText(/已达到查看次数上限/)).toBeVisible();
  // One look at a time, however often the button is pressed.
  click("打开第 1 页，newPaper");
  click("打开第 1 页，newPaper");
  expect(screen.getByText("正在打开第 1 页…")).toBeVisible();
});

test("满两分钟自动清除，从发出请求时起算", async () => {
  await open({ [`POST ${fieldPath}`]: shownFields });
  cite();
  vi.useFakeTimers();
  click("查看原文，姓名与出生信息");
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(screen.getByText("SYNTHETIC")).toBeVisible();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(lookTime - 1);
  });
  expect(screen.getByText("SYNTHETIC")).toBeVisible();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(screen.queryByText("SYNTHETIC")).toBeNull();
  expect(nameGroup().getByRole("status")).toHaveTextContent("已满两分钟");
});

test("没有收到结果时只能用原编号重试，不会重新计次", async () => {
  let turn = 0;
  const { client } = await open({
    [`POST ${fieldPath}`]: (body) => {
      if (!turn++) throw new Error("断线");
      return plainFields(body, "compliance-b", secret);
    },
    [`POST ${pagePath}`]: (body) =>
      turn++ < 3 ? problem(500, "INTERNAL") : image(String(body["page"])),
  });
  cite();
  click("查看原文，姓名与出生信息");
  expect(await nameGroup().findByText(/用原编号重试，不会重复计次/)).toBeVisible();
  // Even a changed case leaves the first look as it was.
  enter("查看的依据编号", "CASE-9");
  click("用原编号重试，姓名与出生信息");
  await screen.findByText("SYNTHETIC");
  click("打开第 1 页，护照资料页");
  await paperBox().findByText(/用原编号重试，不会/);
  click("用原编号重试第 1 页，护照资料页");
  await screen.findByRole("img");
  for (const path of [fieldPath, pagePath]) {
    const [before, after] = sent(client, path);
    expect(after).toEqual(before);
    expect(sent(client, path)).toHaveLength(2);
  }
});

test("重发只得到收据时说明已登记但没有送达，不显示内容", async () => {
  const again = (body: Record<string, string>, audit: object) =>
    receipt(String(body["operationId"]), "compliance-b", { resourceId: first, ...audit });
  await open({
    [`POST ${fieldPath}`]: (body) =>
      reply({ receipt: again(body, { kind: "WALLET_VIEW_FIELDS", newValue: "NAME" }) }),
    [`POST ${pagePath}`]: (body) =>
      reply(again(body, { kind: "WALLET_VIEW_PAPER", newValue: `${paper}:1` })),
  });
  cite();
  click("查看原文，姓名与出生信息");
  expect(await nameGroup().findByText(/没有送达本页/)).toBeVisible();
  click("打开第 1 页，护照资料页");
  expect(await paperBox().findByText(/没有送达本页/)).toBeVisible();
  expect(button("查看原文，姓名与出生信息")).toBeEnabled();
});

test("收据的人员、编号、对象或内容与请求不符时不显示原文", async () => {
  const wrong: Record<string, (body: Record<string, string>) => object> = {
    人员: (body) => JSON.parse(plainFields(body, "compliance-a", secret).body),
    组别: (body) =>
      JSON.parse(plainFields({ ...body, section: "DOCUMENT" }, "compliance-b", secret).body),
    申请: (body) =>
      JSON.parse(plainFields({ ...body, applicationId: second }, "compliance-b", secret).body),
    编号: (body) =>
      JSON.parse(plainFields({ ...body, operationId: "OTHER" }, "compliance-b", secret).body),
    内容: (body) => {
      const right = JSON.parse(shownFields(body).body);
      return { ...right, disclosure: { ...right.disclosure, section: "DOCUMENT" } };
    },
    受益人: (body) => {
      const right = JSON.parse(shownFields(body).body);
      return { ...right, disclosure: { ...right.disclosure, ownerId: proof } };
    },
    结果: (body) => {
      const right = JSON.parse(shownFields(body).body);
      return { ...right, receipt: { ...right.receipt, status: "SECOND_REVIEW_AWAITED" } };
    },
    类别: (body) => {
      const right = JSON.parse(shownFields(body).body);
      right.receipt.audit.kind = "WALLET_VIEW_PAPER";
      return right;
    },
  };
  for (const [name, make] of Object.entries(wrong)) {
    const { unmount } = await open({ [`POST ${fieldPath}`]: (body) => reply(make(body)) });
    cite();
    click("查看原文，姓名与出生信息");
    expect(await nameGroup().findByText(/没有收到结果/), name).toBeVisible();
    expect(screen.queryByText("SYNTHETIC")).toBeNull();
    unmount();
  }
  // Nor a page beyond the end of the document.
  await open({
    [`POST ${pagePath}`]: (body) => image(String(body["page"]), body["page"] === "1" ? "2" : "1"),
  });
  cite();
  click("打开第 1 页，护照资料页");
  await screen.findByRole("img");
  click("下一页，护照资料页");
  expect(await paperBox().findByText(/没有收到结果/)).toBeVisible();
  expect(screen.queryByRole("img")).toBeNull();
});

test.each([
  [429, "VIEW_LIMITED", "已达到查看次数上限"],
  [429, "PREVIEW_BUSY", "正在处理另一份附件.*只在一分钟内占用一次查看次数"],
  [409, "PREVIEW_UNAVAILABLE", "暂时不能预览附件"],
  [409, "DOCUMENT_UNAVAILABLE", "与登记的不符"],
  [422, "DOCUMENT_ENCRYPTED", "加了密码"],
  [422, "DOCUMENT_TOO_MANY_PAGES", "页数超过上限"],
])("附件查看答 %i %s 时说明原因与去向，不提供原编号重试", async (status, code, text) => {
  await open({ [`POST ${pagePath}`]: () => problem(status, code) });
  cite();
  click("打开第 1 页，护照资料页");
  expect(await paperBox().findByText(new RegExp(text))).toBeVisible();
  expect(button("打开第 1 页，护照资料页")).toBeEnabled();
  expect(screen.queryByRole("img")).toBeNull();
});

test("只有检测通过的附件可以打开，本机不能预览时一律没有打开按钮", async () => {
  const [one] = sample.application.papers;
  const states = ["CLEAN", "QUARANTINED", "REJECTED", "PURGED"];
  const papers = states.map((state, index) => ({
    ...one,
    state,
    attachmentId: `00000000-0000-4000-8000-0000000000b${index}`,
    slot: index ? "wealthProof" : "passport",
    mediaType: index ? "application/pdf" : "image/webp",
  }));
  const { unmount } = await open({}, { papers });
  cite();
  expect(screen.getAllByRole("button", { name: /^打开/ })).toHaveLength(1);
  for (const text of [/检测通过/, /安全检测中/, /未通过安全检测/, /已按保留期限删除/])
    expect(screen.getByText(text)).toBeVisible();
  expect(screen.getByText(/image\/webp · 204,800 字节/)).toBeVisible();
  unmount();
  await open({}, { preview: "UNAVAILABLE", actions: ["REJECT"] });
  cite();
  expect(screen.queryByRole("button", { name: /^打开/ })).toBeNull();
  expect(
    screen.getByText("本机暂时不能预览附件。请联系运维恢复，期间不能通过申请。"),
  ).toBeVisible();
  expect(screen.getByText(/本机暂时不能预览附件，不能通过/)).toBeVisible();
});

test("企业申请按受益人分组查看，附件标出属于哪一位", async () => {
  const [owner] = sample.suspended.owners;
  const [one] = sample.application.papers;
  const other = { ...owner, ownerId: proof, principal: false, controls: true, percent: "" };
  const client = serve(reviewer(), {
    [`GET /wallet/applications/${second}`]: () =>
      reply({
        ...sample.suspended,
        owners: [owner, other],
        papers: [{ ...one, slot: "ownerId", ownerId: proof }],
      }),
    [`POST ${fieldPath}`]: (body) =>
      plainFields(body, "compliance-b", [{ field: "name", value: "SYNTHETIC OWNER" }]),
  });
  render(<WalletCase id={second} desk={desk(client)} back={vi.fn()} />);
  expect(await screen.findByText(/受益人 1.直接负责人，持股 60%/)).toBeVisible();
  expect(screen.getByText(/受益人 2.有实际控制权/)).toBeVisible();
  expect(screen.getByRole("heading", { name: "负责人或受益人身份证明（受益人 2）" })).toBeVisible();
  // A look at a decided application is not part of a first review.
  expect(screen.queryByText("您已看完每一页")).toBeNull();
  cite();
  click("查看原文，受益人 2身份信息");
  expect(await screen.findByText("SYNTHETIC OWNER")).toBeVisible();
  expect(sent(client, fieldPath)[0]).toMatchObject({ ownerId: proof, section: "OWNER" });
});

test.each([
  ["LOCKED", /没有解密钥匙/],
  ["UNREADABLE", /现有钥匙解不开/],
  ["UNKNOWN", /不认识这一版的字段表/],
])("内容状态为 %s 时说明原因，不显示资料也没有通过与拒绝", async (content, text) => {
  await open({}, { content, fields: [], actions: [] });
  expect(within(screen.getByRole("region", { name: "申请资料" })).getByText(text)).toBeVisible();
  expect(screen.getByText(/看不到资料时，不能通过、拒绝、恢复或解除/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /通过初审|拒绝申请/ })).toBeNull();
});

test("申请读不到、不存在、刷新失败与编号不符各有提示，刷新失败时不能作决定", async () => {
  const answers = [
    problem(500, "INTERNAL"),
    problem(404, "NOT_FOUND"),
    problem(404, "OTHER"),
    reply({ ...sample.application, applicationId: second }),
    reply(sample.application),
    problem(503, "UNAVAILABLE"),
  ];
  const back = vi.fn();
  const client = serve(reviewer(), { [`GET ${detail}`]: () => answers.shift() });
  render(<WalletCase id={first} desk={desk(client)} back={back} />);
  expect(screen.getByText("正在读取…")).toBeVisible();
  expect(button("刷新")).toHaveAttribute("aria-disabled", "true");
  click("刷新");
  for (const text of ["没有读到", "没有找到这份申请", "没有读到", "没有读到"]) {
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
    click("刷新");
    await waitFor(() => expect(button("刷新")).toHaveAttribute("aria-disabled", "false"));
  }
  expect(await screen.findByRole("heading", { name: "作出决定" })).toBeVisible();
  click("刷新");
  expect(await screen.findByText(/刷新没有成功，下方是上次读到的内容/)).toBeVisible();
  expect(screen.getByText("SYNTHETICUID0001")).toBeVisible();
  expect(screen.queryByRole("heading", { name: "作出决定" })).toBeNull();
  click("返回名单");
  expect(back).toHaveBeenCalledOnce();
  expect(reads(client, detail)).toBe(6);
});

test("原文与图像不写进网址、标题、本地存储或缓存，关闭后也不留在页面里", async () => {
  const stored = vi.fn();
  vi.stubGlobal("caches", { open: stored });
  const { unmount } = await open({ [`POST ${fieldPath}`]: shownFields, ...page() });
  cite();
  click("查看原文，姓名与出生信息");
  click("打开第 1 页，护照资料页");
  await screen.findByText("SYNTHETIC");
  await screen.findByRole("img");
  const outside = () =>
    [
      location.href,
      document.title,
      JSON.stringify(history.state),
      JSON.stringify({ ...localStorage }),
      JSON.stringify({ ...sessionStorage }),
    ].join("\n");
  for (const text of ["SYNTHETIC", "data:image", "CASE-8"]) expect(outside()).not.toContain(text);
  expect(document.querySelectorAll("a[download], a[href^='data:'], a[href^='blob:']")).toHaveLength(
    0,
  );
  unmount();
  expect(document.body.innerHTML).not.toContain("SYNTHETIC");
  expect(document.body.innerHTML).not.toContain("data:image");
  expect(stored).not.toHaveBeenCalled();
  vi.unstubAllGlobals();
});
