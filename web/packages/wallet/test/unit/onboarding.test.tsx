import { kycKind } from "@lpmm/contracts/kyc";
import {
  countryCodes,
  isMessage,
  kycFields,
  type MessageKey,
  translate,
} from "@lpmm/contracts/wallet";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, test, vi } from "vitest";
import type { Session } from "../../src/api";
import { WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import { draftOf, forms, image, kycServer, paperOf } from "../kyc";
import { account, linksOf } from "../sample";

let locale: "zh-CN" | "en-US" = "zh-CN";
const t = (key: string, params = {}) => translate(locale, key as MessageKey, params);
const user = userEvent.setup();
let picked: File;
beforeEach(() => {
  locale = "zh-CN";
  localStorage.clear();
  window.history.replaceState(null, "", "/app#/onboarding");
  picked = image();
  vi.spyOn(navigator, "language", "get").mockImplementation(() => locale);
  // Choosing in the dialog of the system.
  vi.spyOn(HTMLInputElement.prototype, "click").mockImplementation(function (
    this: HTMLInputElement,
  ) {
    if (this.type !== "file") throw new Error("unexpected click");
    Object.defineProperty(this, "files", { value: [picked], configurable: true });
    this.dispatchEvent(new Event("change"));
  });
});
function open(
  args: Parameters<typeof kycServer> = [],
  change: Partial<Session> = {},
  sandbox?: boolean,
) {
  const { server, gateway } = kycServer(...args);
  const session = { ...account, locale, ...change };
  gateway.read.mockImplementation(async () => ({ ...session, kycStatus: server.progress.status }));
  const props = sandbox === undefined ? {} : { sandbox };
  const view = render(<WalletApp gateway={gateway} links={linksOf()} {...props} />);
  return { server, gateway, view };
}
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const press = (name: string | RegExp) => user.click(button(name));
const form = () => screen.findByRole("heading", { name: t("kyc.details") });
const field = (section: string, id: string) => t(`kyc.field.${section}.${id}`);
function go(hash: string) {
  act(() => {
    window.history.replaceState(null, "", hash);
    window.dispatchEvent(new Event("hashchange"));
  });
}

test("个人资料：类型、声明都不预选，条件字段随国籍出现，逐项报错后提交", async () => {
  const { server, gateway } = open();
  await form();
  expect(screen.getByRole("radio", { name: t("applicantType.INDIVIDUAL") })).not.toBeChecked();
  expect(screen.queryByRole("button", { name: t("kyc.submit") })).toBeNull();
  await user.click(screen.getByRole("radio", { name: t("applicantType.INDIVIDUAL") }));
  expect(screen.getByRole("checkbox")).not.toBeChecked();
  for (const radio of screen.getAllByRole("radio", { name: t("kyc.option.boolean.true") }))
    expect(radio).not.toBeChecked();
  expect(screen.queryByLabelText(field("individual", "chinaIdNumber"))).toBeNull();

  await press(t("kyc.submit"));
  const flaws = await screen.findByRole("group", { name: /^请补充或更正以下/ });
  expect(flaws).toHaveFocus();
  await user.click(within(flaws).getByRole("button", { name: field("individual", "gender") }));
  expect(screen.getByLabelText(field("individual", "gender"))).toHaveFocus();
  await user.click(within(flaws).getByRole("button", { name: t("kyc.slot.passport") }));
  expect(button(`${t("kyc.paper.choose")} ${t("kyc.slot.passport")}`)).toHaveFocus();
  expect(screen.getAllByText(t("form.required")).length).toBeGreaterThan(5);
  expect(screen.getAllByText(t("kyc.paper.required"))).toHaveLength(4);
  expect(gateway.call.mock.calls.map(([name]) => name)).toEqual(["readKyc", "readKycDraft"]);

  const { fields } = forms.china;
  for (const name of ["nationality", "residenceCountry", "idIssuingCountry", "gender"])
    await user.selectOptions(screen.getByLabelText(field("individual", name)), fields[name] ?? "");
  for (const name of ["politicallyExposed", "restrictedCountryTies", "nativeLanguageEnglish"]) {
    const group = screen.getByRole("radiogroup", { name: field("individual", name) });
    await user.click(within(group).getByRole("radio", { name: t("kyc.option.boolean.false") }));
  }
  fireEvent.change(screen.getByLabelText(field("individual", "phone")), {
    target: { value: "13800000000" },
  });
  // Marked still, with another reason.
  expect(screen.getByText(t("kyc.wrong.phone"))).toBeVisible();
  for (const [name, value] of Object.entries(fields)) {
    const control = screen.queryByLabelText(field("individual", name));
    if (control && !control.matches("select, [role=radiogroup], [type=checkbox]"))
      fireEvent.change(control, { target: { value } });
  }
  await user.click(screen.getByRole("checkbox"));
  await user.click(screen.getByRole("checkbox"));
  await user.click(screen.getByRole("checkbox"));
  for (const { slot } of forms.china.documents)
    await press(`${t("kyc.paper.choose")} ${t(`kyc.slot.${slot}`)}`);
  await waitFor(() => expect(gateway.upload).toHaveBeenCalledTimes(6));
  await waitFor(() => expect(screen.getAllByText(t("scanStatus.QUARANTINED"))).toHaveLength(6));
  expect(screen.queryByRole("group", { name: /^请补充或更正以下/ })).toBeNull();
  expect(server.draft?.fields).not.toHaveProperty("declaration");

  await press(t("kyc.submit"));
  expect(await screen.findByText(t("kyc.scanning"))).toBeVisible();
  expect(server.submitted).toHaveLength(0);
  const draft = server.draft ?? draftOf("china");
  const attachments = draft.attachments.map((paper) => ({ ...paper, scanStatus: "CLEAN" }));
  server.draft = { ...draft, attachments };
  await press(t("kyc.scan.refresh"));
  await waitFor(() => expect(screen.getAllByText(t("scanStatus.CLEAN"))).toHaveLength(6));
  expect(screen.queryByText(t("kyc.scanning"))).toBeNull();
  await press(t("kyc.submit"));
  expect(await screen.findByText(t("kyc.locked"))).toBeVisible();
  expect(server.draft.fields).toEqual(fields);
  expect(screen.getByText(t("kycStatus.PENDING_INTERNAL"))).toBeVisible();
  expect(screen.queryByRole("textbox")).toBeNull();
});

test("企业资料：负责人逐个增删，移除须确认，最多 20 人", async () => {
  const { server } = open();
  await form();
  await user.click(screen.getByRole("radio", { name: t("applicantType.BUSINESS") }));
  const people = () => screen.getAllByRole("group", { name: /^第 \d+ 人$/ });
  expect(people()).toHaveLength(1);
  await press(t("kyc.owners.add"));
  expect(people()).toHaveLength(2);
  const second = within(people()[1] as HTMLElement);
  expect(second.getByLabelText(field("owner", "name"))).toHaveFocus();
  await user.type(second.getByLabelText(field("owner", "name")), "Kim Sample");
  expect(second.queryByLabelText(field("owner", "controlDescription"))).toBeNull();
  const control = second.getByRole("radiogroup", { name: field("owner", "control") });
  await user.click(within(control).getByRole("radio", { name: t("kyc.option.boolean.true") }));
  expect(second.getByLabelText(field("owner", "controlDescription"))).toBeVisible();

  const remove = (n: number, key = "remove") =>
    press(`${t(`kyc.owner.${key}`)} ${t("kyc.owner", { n: String(n) })}`);
  await remove(1);
  await user.click(button(t("kyc.owner.stay")));
  expect(people()).toHaveLength(2);
  await remove(1);
  await remove(1, "confirm");
  expect(people()).toHaveLength(1);
  expect(screen.getByRole("heading", { name: t("kyc.owners") })).toHaveFocus();
  expect(screen.getByLabelText(field("owner", "name"))).toHaveValue("Kim Sample");
  for (let n = 1; n < 20; n += 1) fireEvent.click(button(t("kyc.owners.add")));
  expect(people()).toHaveLength(20);
  expect(button(t("kyc.owners.add"))).toHaveAttribute("aria-disabled", "true");
  expect(screen.getByText(t("kyc.owners.full", { max: "20" }))).toBeVisible();
  fireEvent.click(button(t("kyc.owners.add")));
  expect(people()).toHaveLength(20);
  await press(t("kyc.save"));
  expect(await screen.findByText(/^已保存于/)).toBeVisible();
  expect(server.draft?.owners).toHaveLength(20);
});

test("企业名单没有直接负责人、与申报不符时说明规则", async () => {
  const draft = draftOf("company");
  const [first, second] = draft.owners as [(typeof draft.owners)[0], (typeof draft.owners)[0]];
  const owners = [
    { ...first, fields: { ...first.fields, principal: "false", percent: "10", idNumber: "" } },
    second,
  ];
  open([{ ...draft, owners, fields: { ...draft.fields, ownersAboveThreshold: "false" } }]);
  await form();
  await user.click(screen.getByRole("checkbox"));
  await press(t("kyc.submit"));
  const flaws = await screen.findByRole("group", { name: /^请补充或更正以下/ });
  await user.click(within(flaws).getByRole("button", { name: t("kyc.owners") }));
  expect(button(t("kyc.owners.add"))).toHaveFocus();
  expect(screen.getByText(t("kyc.owners.missing"))).toBeVisible();
  expect(screen.getByText(t("kyc.rule.ownersAboveThreshold"))).toBeVisible();
  expect(screen.getByText(t("kyc.wrong.percent"))).toBeVisible();
  const label = `${t("kyc.owner", { n: "1" })} · ${field("owner", "idNumber")}`;
  await user.click(within(flaws).getByRole("button", { name: label }));
  expect(screen.getAllByLabelText(field("owner", "idNumber"))[0]).toHaveFocus();
});

test("改选国家后原来的州名不在名单里，要求重新选择；回车不会提交", async () => {
  const draft = draftOf("america");
  const { gateway } = open([{ ...draft, fields: { ...draft.fields, state: "Somewhere" } }]);
  await form();
  expect(screen.getByLabelText(field("individual", "state"))).toHaveValue("");
  await user.click(screen.getByRole("checkbox"));
  await user.type(screen.getByLabelText(field("individual", "city")), "{Enter}");
  expect(fireEvent.submit(document.querySelector(".kyc-form") as HTMLFormElement)).toBe(false);
  expect(screen.queryByRole("group", { name: /^请补充或更正以下/ })).toBeNull();
  await press(t("kyc.submit"));
  const state = screen.getByLabelText(field("individual", "state"));
  expect(state).toHaveAccessibleDescription(t("kyc.choose"));
  expect(gateway.call.mock.calls.map(([name]) => name)).toEqual(["readKyc", "readKycDraft"]);
});

test("已保存的资料一次显示完整，不先闪出空表单", async () => {
  // At the very moment when the form enters the page.
  const seen: number[] = [];
  for (const way of ["appendChild", "insertBefore"] as const) {
    const plain = Node.prototype[way] as (...args: unknown[]) => Node;
    vi.spyOn(Node.prototype, way).mockImplementation(function (this: Node, ...args: unknown[]) {
      const [node] = args as unknown as [Element];
      if (this.isConnected && node.matches?.(".kyc-form"))
        seen.push(node.querySelectorAll("select").length);
      return plain.apply(this, args) as never;
    });
  }
  open([draftOf("elsewhere")]);
  await form();
  expect(seen).toEqual([document.querySelectorAll("select").length]);
  expect(seen).not.toEqual([0]);
});

test("别处已更新时列出不同之处，选择前不能保存，选择后焦点回到资料", async () => {
  const { server } = open([draftOf("america")]);
  await form();
  server.change({ city: "Elsewhere", nationality: "CA", postalCode: "" });
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  expect(screen.getByText(t("kyc.unsaved"))).toBeVisible();
  await press(t("kyc.save"));
  const alert = (await screen.findByText(t("kyc.conflict"))).parentElement as HTMLElement;
  const rows = within(alert)
    .getAllByRole("row")
    .map((row) => row.textContent);
  expect(rows).toContain(`${field("individual", "city")}MineElsewhere`);
  expect(rows).toContain(`${field("individual", "nationality")}美国加拿大`);
  expect(rows).toContain(`${field("individual", "postalCode")}10001${t("kyc.conflict.empty")}`);
  expect(button(t("kyc.save"))).toHaveAttribute("aria-disabled", "true");
  await press(t("kyc.save"));
  await press(t("kyc.submit"));
  await press(`${t("kyc.paper.replace")} ${t("kyc.slot.passport")}`);
  await press(`${t("kyc.paper.remove")} ${t("kyc.slot.passport")}`);
  expect(server.draft?.revision).toBe("4");
  await press(t("kyc.conflict.take"));
  expect(screen.getByLabelText(field("individual", "city"))).toHaveValue("Elsewhere");
  expect(screen.getByLabelText(field("individual", "nationality"))).toHaveValue("CA");
  expect(await form()).toHaveFocus();
  server.change({ city: "Again" });
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  await press(t("kyc.save"));
  await press(
    await screen
      .findByRole("button", { name: t("kyc.conflict.keep") })
      .then(() => t("kyc.conflict.keep")),
  );
  await press(t("kyc.save"));
  await waitFor(() => expect(server.draft?.fields.city).toBe("Mine"));
});

test("别处换了类型或名单时按类型和人列出", async () => {
  const company = draftOf("company");
  const { server } = open([company]);
  await form();
  const [first] = company.owners as [(typeof company.owners)[0]];
  const other = { ownerId: paperOf(77, "").attachmentId, fields: { name: "New" } };
  server.change(
    {},
    { owners: [{ ...first, fields: { ...first.fields, idType: "NATIONAL_ID" } }, other] },
  );
  fireEvent.change(screen.getByLabelText(field("business", "companyName")), {
    target: { value: "Mine Inc" },
  });
  await press(t("kyc.save"));
  const alert = (await screen.findByText(t("kyc.conflict"))).parentElement as HTMLElement;
  const texts = () =>
    within(alert)
      .getAllByRole("row")
      .map((row) => row.textContent);
  const [present, absent] = [t("kyc.conflict.present"), t("kyc.conflict.absent")];
  expect(texts().slice(1)).toEqual([
    `${field("business", "companyName")}Mine IncSample Inc`,
    `第 1 人 · ${field("owner", "idType")}${t("kyc.option.idType.PASSPORT")}${t("kyc.option.idType.NATIONAL_ID")}`,
    `第 2 人${present}${absent}`,
    `已保存名单的第 2 人${absent}${present}`,
  ]);
  await press(t("kyc.conflict.keep"));
  server.draft = { ...draftOf("elsewhere"), revision: "9" };
  await press(t("kyc.save"));
  await screen.findByText(t("kyc.conflict"));
  expect(
    screen.getByRole("row", {
      name: `${t("kyc.type")} ${t("applicantType.BUSINESS")} ${t("applicantType.INDIVIDUAL")}`,
    }),
  ).toBeVisible();
});

test("换类型须说明会替换已保存的资料，之前类型的附件列为不再需要，可以删除", async () => {
  const { server } = open([
    draftOf("elsewhere", { attachments: [paperOf(1, "passport", { size: 3 << 20 })] }),
  ]);
  await form();
  expect(screen.getByText(/^3\.0 MB/)).toBeVisible();
  await user.click(screen.getByRole("radio", { name: t("applicantType.BUSINESS") }));
  expect(screen.getByText(t("kyc.type.replace"))).toBeVisible();
  expect(screen.getByText(t("kyc.papers.extra"))).toBeVisible();
  await press(t("kyc.submit"));
  const flaws = await screen.findByRole("group", { name: /^请补充或更正以下/ });
  await user.click(within(flaws).getByRole("button", { name: t("kyc.papers.extra") }));
  const remove = button(`${t("kyc.paper.remove")} ${t("kyc.slot.passport")}`);
  expect(remove).toHaveFocus();
  await user.click(remove);
  await waitFor(() => expect(server.draft?.attachments).toEqual([]));
  expect(screen.queryByText(t("kyc.papers.extra"))).toBeNull();
});

test("填写要求已更新时只能刷新页面", async () => {
  open([draftOf("elsewhere", { schemaVersion: kycFields.version + 1 })]);
  expect(await screen.findByText(t("kyc.outdated"))).toBeVisible();
  const reload = vi.fn();
  vi.stubGlobal("location", { ...window.location, reload });
  await press(t("kyc.reload"));
  expect(reload).toHaveBeenCalledTimes(1);
  vi.unstubAllGlobals();
});

test("附件各态：上传中、未配置存储、中断重传、放弃、未通过检查", async () => {
  const harmful = paperOf(1, "passport", { scanStatus: "REJECTED" });
  const { gateway } = open([draftOf("elsewhere", { attachments: [harmful] })]);
  await form();
  expect(screen.getByText(t("scanStatus.REJECTED"))).toBeVisible();
  expect(screen.getByText(t("kyc.paper.harmful"))).toBeVisible();
  const slot = t("kyc.slot.wealthProof");
  const choose = `${t("kyc.paper.choose")} ${slot}`;
  let refuse: (reason: unknown) => void = () => undefined;
  gateway.upload.mockReturnValueOnce(new Promise((_, reject) => (refuse = reject)));
  await press(choose);
  expect(await screen.findByText(t("kyc.paper.sending"))).toBeVisible();
  // One at a time for a place, and nothing is submitted meanwhile.
  await press(choose);
  await press(t("kyc.save"));
  await press(t("kyc.submit"));
  expect(screen.getByText(t("kyc.uploading"))).toBeVisible();
  await press(`${t("kyc.paper.choose")} ${t("kyc.slot.addressProof")}`);
  expect(await screen.findByText(t("kyc.paper.waiting"))).toBeVisible();
  expect(gateway.upload).toHaveBeenCalledTimes(1);
  const soon = new Date(Date.now() + 1500).toISOString();
  await act(async () => refuse(new WalletFailure("UNAVAILABLE", soon)));
  expect(await screen.findByText(t("kyc.paper.busy"))).toBeVisible();
  await waitFor(() => expect(gateway.upload).toHaveBeenCalledTimes(2));

  gateway.upload.mockRejectedValueOnce(new TypeError("lost"));
  const again = `${t("kyc.paper.retry")} ${slot}`;
  expect(button(again)).toHaveAttribute("aria-disabled", "true");
  await press(again);
  expect(gateway.upload.mock.calls.filter(([p]) => p.slot === "wealthProof")).toHaveLength(1);
  await waitFor(() => expect(button(again)).toHaveAttribute("aria-disabled", "false"), {
    timeout: 4000,
  });
  await press(again);
  expect(await screen.findByText(t("kyc.paper.unknown"))).toBeVisible();
  const ids = () =>
    gateway.upload.mock.calls
      .filter(([p]) => p.slot === "wealthProof")
      .map(([p]) => p.attachmentId);
  expect(new Set(ids()).size).toBe(1);
  await press(`${t("kyc.paper.discard")} ${slot}`);
  expect(button(choose)).toHaveFocus();
  expect(screen.queryByText(t("kyc.uploading"))).toBeNull();

  picked = image("a.gif", "image/gif");
  await press(choose);
  expect(await screen.findByText(t("problem.ATTACHMENT_INVALID"))).toBeVisible();
  expect(screen.queryByRole("button", { name: again })).toBeNull();
  // No document store: another try is not offered, and the page says so plainly.
  picked = image();
  gateway.upload.mockRejectedValueOnce(new WalletFailure("UPLOADS_CLOSED"));
  await press(choose);
  expect(await screen.findByText(t("kyc.paper.closed"))).toBeVisible();
  expect(t("kyc.paper.closed")).not.toMatch(/稍后|分钟|小时/);
  expect(screen.queryByRole("button", { name: again })).toBeNull();
});

test("服务端故障不说成附件较多：没有给出时间的拒绝只说暂时不可用，断线与坏答复说结果未知", async () => {
  const { gateway } = open([draftOf("elsewhere")]);
  await form();
  const slot = t("kyc.slot.passport");
  gateway.upload.mockRejectedValueOnce(new WalletFailure("UNAVAILABLE"));
  await press(`${t("kyc.paper.replace")} ${slot}`);
  expect(await screen.findByText(t("problem.UNAVAILABLE"))).toBeVisible();
  expect(screen.queryByText(t("kyc.paper.busy"))).toBeNull();
  expect(button(`${t("kyc.paper.retry")} ${slot}`)).toHaveAttribute("aria-disabled", "true");
  gateway.upload.mockRejectedValueOnce(new TypeError("unexpected reply type"));
  await press(`${t("kyc.paper.replace")} ${slot}`);
  expect(await screen.findByText(t("kyc.paper.unknown"))).toBeVisible();
  expect(screen.queryByText(t("kyc.paper.busy"))).toBeNull();
});

test("选附件前保存草稿失败，不说成附件较多，可以立即重传", async () => {
  const { gateway } = open();
  await form();
  await user.click(screen.getByRole("radio", { name: t("applicantType.INDIVIDUAL") }));
  const slot = t("kyc.slot.passport");
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAVAILABLE"));
  await press(`${t("kyc.paper.choose")} ${slot}`);
  const again = await screen.findByRole("button", { name: `${t("kyc.paper.retry")} ${slot}` });
  expect(screen.getAllByText(t("problem.UNAVAILABLE"))[0]).toBeVisible();
  expect(screen.queryByText(t("kyc.paper.busy"))).toBeNull();
  expect(again).toHaveAttribute("aria-disabled", "false");
  expect(gateway.upload).not.toHaveBeenCalled();
});

test("冲突未解决时不能重传", async () => {
  const waiting = paperOf(9, "addressProof", { scanStatus: "QUARANTINED" });
  const { server, gateway } = open([draftOf("elsewhere", { attachments: [waiting] })]);
  await form();
  gateway.upload.mockRejectedValueOnce(new TypeError("lost"));
  const slot = t("kyc.slot.passport");
  await press(`${t("kyc.paper.choose")} ${slot}`);
  const again = await screen.findByRole("button", { name: `${t("kyc.paper.retry")} ${slot}` });
  server.change({ city: "Elsewhere" });
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  await press(t("kyc.save"));
  await screen.findByText(t("kyc.conflict"));
  const reads = gateway.call.mock.calls.length;
  await user.click(again);
  await press(t("kyc.scan.refresh"));
  expect(gateway.upload).toHaveBeenCalledTimes(1);
  expect(screen.queryByText(t("kyc.paper.waiting"))).toBeNull();
  expect(gateway.call).toHaveBeenCalledTimes(reads);
});

test("各审核状态只读展示进度，停留处按实说明，不能修改", async () => {
  for (const [status, note] of [
    ["PENDING_INTERNAL", undefined],
    ["APPROVED_INTERNAL", "kyc.next.APPROVED_INTERNAL"],
    ["APPROVED_KYC_VENDOR", "kyc.next.APPROVED_KYC_VENDOR"],
    ["APPROVED_KYC_VENDOR", "kyc.next.banking"],
  ] as const) {
    const bankingOpen = note === "kyc.next.banking";
    const decidedAt = "2026-12-24T04:00:00.000Z";
    const stages = [
      { stage: "INTERNAL", status: "APPROVED", decidedAt },
      { stage: "KYC_VENDOR", status: "WAITING" },
    ];
    const { view, gateway } = open([
      undefined,
      { status, stages, submittedAt: decidedAt, bankingOpen },
    ]);
    expect(await screen.findByText(t("kyc.locked"))).toBeVisible();
    expect(screen.getByText(t(`kycStatus.${status}`))).toBeVisible();
    expect(screen.getAllByRole("listitem").map((row) => row.textContent)).toContain(
      `${t("stage.KYC_VENDOR")}${t("stageStatus.WAITING")}`,
    );
    if (note) expect(screen.getByText(t(note))).toBeVisible();
    expect(gateway.call.mock.calls.map(([name]) => name)).toEqual(["readKyc"]);
    await press(t("kyc.refresh"));
    await waitFor(() => expect(gateway.call).toHaveBeenCalledTimes(2));
    view.unmount();
  }
});

test("进度已通过而会话还旧时重新核对会话，随即开放资产", async () => {
  const { server, gateway } = open([undefined, { status: "PENDING_VA_PROVIDER" }]);
  await screen.findByText(t("kyc.locked"));
  expect(gateway.read).toHaveBeenCalledTimes(1);
  server.progress = { ...server.progress, status: "ACTIVE" };
  await press(t("kyc.refresh"));
  await waitFor(() => expect(gateway.read).toHaveBeenCalledTimes(2));
  expect(await screen.findByRole("heading", { level: 1, name: t("page.assets") })).toBeVisible();
});

test("被拒时显示原因与已保留的资料，修改后重新提交", async () => {
  const rejectionReason = "Synthetic reason.";
  const { server } = open([
    draftOf("elsewhere"),
    { status: "REJECTED_KYC_VENDOR", rejectionReason, version: 1, canResubmit: true },
  ]);
  expect(await screen.findByText(rejectionReason)).toBeVisible();
  await form();
  expect(screen.getByText(t("kyc.again"))).toBeVisible();
  expect(screen.queryByText(t("kyc.locked"))).toBeNull();
  await user.click(screen.getByRole("checkbox"));
  await press(t("kyc.resubmit"));
  await screen.findByText(t("kyc.locked"));
  expect(server.submitted).toHaveLength(1);
});

test("能否重提只看服务端答复：被拒或终止但未放行时只说明，放行后才出现表单", async () => {
  for (const status of ["REJECTED_INTERNAL", "CLOSED"]) {
    const { server, view, gateway } = open([draftOf("elsewhere"), { status }]);
    expect(await screen.findByText(/^目前不能重新提交/)).toBeVisible();
    expect(screen.getByText(t(`kycStatus.${status}`))).toBeVisible();
    expect(screen.queryAllByText(t("kyc.reason.none"))).toHaveLength(status === "CLOSED" ? 0 : 1);
    expect(screen.queryByText(t("kyc.locked"))).toBeNull();
    expect(screen.queryByText(t("kyc.again"))).toBeNull();
    expect(gateway.call.mock.calls.map(([name]) => name)).toEqual(["readKyc"]);
    server.progress = { ...server.progress, canResubmit: true };
    await press(t("kyc.refresh"));
    await form();
    expect(screen.getByText(t("kyc.again"))).toBeVisible();
    view.unmount();
  }
});

test("没有进度记录时按会话状态处理，不猜测能否重提", async () => {
  const { gateway } = open([draftOf("elsewhere"), { status: "REJECTED_INTERNAL" }]);
  gateway.call.mockRejectedValue(new WalletFailure("NOT_FOUND"));
  expect(await screen.findByText(t("kyc.reason.none"))).toBeVisible();
  expect(screen.queryByRole("heading", { name: t("kyc.details") })).toBeNull();
});

test("另一标签页已提交时，本页留下的修改随之作废", async () => {
  const { server } = open([draftOf("elsewhere")]);
  await form();
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  go("#/account");
  expect(
    await screen.findByText(t("notice.kycUnsaved", { page: t("page.onboarding") })),
  ).toBeVisible();
  server.progress = { ...server.progress, status: "PENDING_INTERNAL" };
  go("#/onboarding");
  await screen.findByText(t("kyc.locked"));
  const leaving = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(leaving);
  expect(leaving.defaultPrevented).toBe(false);
});

test("未保存的修改在换页后仍在，刷新、关闭和退出都先提醒", async () => {
  const { gateway } = open([draftOf("elsewhere")]);
  await form();
  const leave = () => {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
  };
  expect(leave()).toBe(false);
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  expect(leave()).toBe(true);
  go("#/account");
  await screen.findByRole("heading", { level: 1, name: t("page.account") });
  expect(leave()).toBe(true);
  go("#/onboarding");
  await form();
  expect(screen.getByLabelText(field("individual", "city"))).toHaveValue("Mine");
  expect(document.documentElement.outerHTML).not.toContain("Mine");
  await press(t("action.signOut"));
  expect(gateway.signOut).not.toHaveBeenCalled();
  expect(screen.getByText(t("shell.signOutUnsaved"))).toBeVisible();
  await press(t("action.signOut"));
  await screen.findByRole("heading", { level: 1, name: t("page.signIn") });
  expect(gateway.signOut).toHaveBeenCalledTimes(1);
  expect(leave()).toBe(false);
});

test("保存之后不再提醒，已弹出的退出提示随之收起", async () => {
  open([draftOf("elsewhere")]);
  await form();
  fireEvent.change(screen.getByLabelText(field("individual", "city")), {
    target: { value: "Mine" },
  });
  await press(t("action.signOut"));
  await press(t("kyc.save"));
  await screen.findByText(/^已保存于/);
  expect(screen.queryByText(t("shell.signOutUnsaved"))).toBeNull();
  go("#/account");
  await screen.findByRole("heading", { level: 1, name: t("page.account") });
  expect(screen.queryByText(t("notice.kycUnsaved", { page: t("page.onboarding") }))).toBeNull();
});

test("填写要求换版后说明为何没有提交，声明须重新勾选", async () => {
  const draft = draftOf("elsewhere");
  const { server } = open([{ ...draft, fields: { ...draft.fields, declaration: "true" } }]);
  server.savedFor = kycFields.version - 1;
  await form();
  expect(screen.getByRole("checkbox")).not.toBeChecked();
  await user.click(screen.getByRole("checkbox"));
  await press(t("kyc.submit"));
  expect(await screen.findByText(t("kyc.renewed"))).toBeVisible();
  expect(screen.getByRole("checkbox")).not.toBeChecked();
  expect(screen.getByText(t("kyc.wrong.accepted"))).toBeVisible();
  expect(server.submitted).toHaveLength(0);
  await user.click(screen.getByRole("checkbox"));
  await press(t("kyc.submit"));
  await screen.findByText(t("kyc.locked"));
  expect(server.submitted).toHaveLength(1);
});

test("提交等待答复期间不能修改，被拒后照常可改，已填内容仍在", async () => {
  const { gateway } = open([draftOf("elsewhere")]);
  await form();
  const city = () => screen.getByLabelText(field("individual", "city"));
  fireEvent.change(city(), { target: { value: "Mine" } });
  await user.click(screen.getByRole("checkbox"));
  let refuse: (reason: unknown) => void = () => undefined;
  const call = gateway.call.getMockImplementation() as (...args: unknown[]) => Promise<unknown>;
  gateway.call.mockImplementation((name, ...rest) =>
    name === "submitKyc" ? new Promise((_, reject) => (refuse = reject)) : call(name, ...rest),
  );
  const inputs = () =>
    ["textbox", "combobox", "radio", "checkbox"].flatMap((role) => screen.getAllByRole(role));
  for (const control of inputs()) expect(control).toBeEnabled();
  await press(t("kyc.submit"));
  await waitFor(() => expect(city()).toBeDisabled());
  for (const control of inputs()) expect(control).toBeDisabled();
  expect(button(`${t("kyc.paper.replace")} ${t("kyc.slot.passport")}`)).toBeDisabled();
  // The button that was pressed keeps the focus.
  expect(button(t("form.sending"))).toHaveFocus();
  await waitFor(() =>
    expect(gateway.call.mock.calls.some(([name]) => name === "submitKyc")).toBe(true),
  );
  await act(async () => refuse(new WalletFailure("RATE_LIMITED")));
  expect(city()).toBeEnabled();
  expect(city()).toHaveValue("Mine");
  expect(screen.getByRole("checkbox")).toBeChecked();
});

test("移除负责人后，留下的附件说明属于已移出名单的人，不编号", async () => {
  const company = draftOf("company");
  const { ownerId } = company.owners.at(-1) as (typeof company.owners)[0];
  // Refused by the scanner, so it is named among the flaws.
  const attachments = company.attachments.map((paper) =>
    paper.ownerId === ownerId ? { ...paper, scanStatus: "REJECTED" } : paper,
  );
  open([{ ...company, attachments }]);
  await form();
  const person = t("kyc.owner", { n: String(company.owners.length) });
  await press(`${t("kyc.owner.remove")} ${person}`);
  await press(`${t("kyc.owner.confirm")} ${person}`);
  await press(t("kyc.submit"));
  const gone = `${t("kyc.owner.gone")} · ${t("kyc.slot.ownerId")}`;
  const flaws = await screen.findByRole("group", { name: /^请补充或更正以下/ });
  await user.click(within(flaws).getByRole("button", { name: gone }));
  expect(button(`${t("kyc.paper.remove")} ${gone}`)).toHaveFocus();
  expect(document.body.textContent).not.toContain("第 0 人");
});

test("取消勾选的声明不算数，还有没传成的附件时不提交", async () => {
  const { server } = open([draftOf("elsewhere")]);
  await form();
  await user.click(screen.getByRole("checkbox"));
  await user.click(screen.getByRole("checkbox"));
  await press(t("kyc.submit"));
  expect(await screen.findByText(t("kyc.wrong.accepted"))).toBeVisible();
  await user.click(screen.getByRole("checkbox"));
  picked = image("a.gif", "image/gif");
  const slot = t("kyc.slot.passport");
  await press(`${t("kyc.paper.replace")} ${slot}`);
  await press(t("kyc.submit"));
  expect(await screen.findByText(t("kyc.uploading"))).toBeVisible();
  expect(server.submitted).toHaveLength(0);
  await press(`${t("kyc.paper.discard")} ${slot}`);
  await press(t("kyc.submit"));
  await screen.findByText(t("kyc.locked"));
  expect(server.submitted).toHaveLength(1);
});

test("测试环境提示默认显示，只有明确写明生产才不显示", async () => {
  const { view } = open([draftOf("elsewhere")]);
  await form();
  expect(screen.getAllByText(t("kyc.sandbox"))).toHaveLength(2);
  view.unmount();
  open([draftOf("elsewhere")], {}, false);
  await form();
  expect(screen.queryByText(t("kyc.sandbox"))).toBeNull();
});

function look(at: "hidden" | "visible") {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(at);
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
}
test("切到后台再回来，焦点回到原来的下拉框和内容", async () => {
  const { server } = open([draftOf("elsewhere")]);
  await form();
  const gender = screen.getByLabelText(field("individual", "gender"));
  await user.selectOptions(gender, "MALE");
  gender.focus();
  look("hidden");
  look("visible");
  await form();
  await waitFor(() => expect(screen.getByLabelText(field("individual", "gender"))).toHaveFocus());
  expect(screen.getByLabelText(field("individual", "gender"))).toHaveValue("MALE");
  // Meanwhile the questions may have changed, and the field is gone.
  look("hidden");
  server.change({}, { schemaVersion: kycFields.version + 1 });
  look("visible");
  expect(await screen.findByText(t("kyc.outdated"))).toBeVisible();
});

test("资料清单里的每个字段、选项、附件都有中英文案，国家都有名称", async () => {
  const { individual, business } = kycFields;
  // One table serves both languages with the same keys.
  for (const [section, { fields }] of [
    ["individual", individual],
    ["business", business],
    ["owner", business.owners],
  ] as const)
    for (const { id, type } of fields) {
      expect(isMessage(`kyc.field.${section}.${id}`), id).toBe(true);
      const kind = kycKind(type);
      for (const value of kind.values ?? [])
        expect(isMessage(`kyc.option.${type}.${value}`), `${type}.${value}`).toBe(true);
      const chosen =
        kind.values || kind.algorithm === "iso3166-1-alpha2" || kind.algorithm === "usStates";
      if (!chosen && !(type in { text: 1, longText: 1, documentNumber: 1, hanName: 1 }))
        expect(isMessage(`kyc.wrong.${type}`), type).toBe(true);
    }
  for (const { slot } of [
    ...individual.attachments,
    ...business.attachments,
    ...business.owners.attachments,
  ])
    expect(isMessage(`kyc.slot.${slot}`), slot).toBe(true);
  locale = "en-US";
  open([draftOf("america")]);
  await form();
  const options = [
    ...(screen.getByLabelText(field("individual", "nationality")) as HTMLSelectElement).options,
  ];
  expect(options).toHaveLength(countryCodes.length + 1);
  expect(options.every((option) => option.text.length > 2)).toBe(true);
  expect(options.find((option) => option.value === "FR")?.text).toBe("France");
});
