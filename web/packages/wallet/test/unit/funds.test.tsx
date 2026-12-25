import { brand, type MessageKey, translate } from "@lpmm/contracts/wallet";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, test, vi } from "vitest";
import { formatTime } from "../../src/format";
import { type Session, WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import {
  address,
  chains,
  checksummed,
  code,
  fundPassword,
  fundsServer,
  overview,
  wire,
} from "../funds";
import { account, gatewayOf, linksOf, token } from "../sample";

const zh = (key: MessageKey, params = {}) => translate("zh-CN", key, params);
let hidden = false;
beforeEach(() => {
  hidden = false;
  localStorage.clear();
  vi.spyOn(navigator, "language", "get").mockReturnValue("zh-CN");
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
});
const own: Session = { ...account, locale: "zh-CN" };
const lost = new TypeError("lost");

function open(path: string, session: Partial<Session> = {}, sandbox = true) {
  window.history.replaceState(null, "", `/app#${path}`);
  const { funds, handlers } = fundsServer((name) => new WalletFailure(name));
  const gateway = gatewayOf({ ...own, ...session }, handlers);
  const links = linksOf();
  const view = render(<WalletApp gateway={gateway} links={links} sandbox={sandbox} />);
  const asked = (name: string) => gateway.call.mock.calls.filter(([call]) => call === name);
  return { ...view, funds, handlers, gateway, links, asked };
}
const title = (key: MessageKey) => screen.findByRole("heading", { level: 1, name: zh(key) });
const step = (key: MessageKey) => screen.findByRole("heading", { level: 2, name: zh(key) });
const see = (key: MessageKey, params = {}) => screen.findByText(zh(key, params));
const button = (name: string) => screen.getByRole("button", { name });
const press = (key: MessageKey) => userEvent.click(button(zh(key)));
const field = (key: MessageKey) => screen.getByLabelText<HTMLInputElement>(zh(key));
const type = (key: MessageKey, text: string) => userEvent.type(field(key), text);
const pick = (rail: "USD_ABA" | "USD_SWIFT" | "ERC20" | "TRC20" | "SOL") =>
  userEvent.selectOptions(field("recipients.rail"), rail);
const alarm = (key: MessageKey, params = {}) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(zh(key, params)));
const text = () => screen.getByRole("main").textContent ?? "";
/** What a script, an extension or the next user of this browser could read. */
const kept = () =>
  [
    document.documentElement.outerHTML,
    window.location.href,
    JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
  ].join(" ");
const look = (next: boolean) =>
  act(async () => {
    hidden = next;
    document.dispatchEvent(new Event("visibilitychange"));
  });
function follow(link: string) {
  act(() => {
    window.history.replaceState(null, "", link);
    window.dispatchEvent(new Event("hashchange"));
  });
}

test("资产：金额、估值与时刻原样取自服务端，注明估值不含挂账", async () => {
  open("/assets");
  await title("page.assets");
  const usd = within(await screen.findByRole("region", { name: "USD" }));
  expect(usd.getAllByRole("definition").map((row) => row.textContent)).toEqual([
    "1,250.50 USD",
    "100.00 USD",
    "7.25 USD",
  ]);
  const usdt = within(screen.getByRole("region", { name: "USDT" }));
  expect(usdt.getAllByRole("definition").map((row) => row.textContent)).toEqual([
    "320.123456 USDT",
    "0.000000 USDT",
    "0.000000 USDT",
  ]);
  expect(screen.getByText("1,670.62 USD")).toBeVisible();
  expect(await see("assets.estimateNote")).toBeVisible();
  const time = formatTime(overview.asOf, "zh-CN");
  expect(await see("assets.asOf", { time })).toBeVisible();
});

test("资产：没有估值、缺少或重复的币种写暂无，不当成零；刷新重新读取", async () => {
  const { funds, asked } = open("/assets");
  await screen.findByText("1,670.62 USD");
  const [usd] = overview.items;
  if (!usd) throw new Error("no sample");
  funds.overview = { items: [usd, usd], asOf: overview.asOf };
  const refresh = button(zh("assets.refresh"));
  await userEvent.click(refresh);
  await waitFor(() => expect(screen.getAllByText(zh("assets.none"))).toHaveLength(7));
  expect(text()).not.toMatch(/\d USD/);
  expect(refresh).toHaveFocus();
  expect(asked("readAssets")).toHaveLength(2);
});

test("资产：读取失败可重试，没有记录时照实说明", async () => {
  const { gateway } = open("/assets");
  await screen.findByText("1,670.62 USD");
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAVAILABLE"));
  await press("assets.refresh");
  await alarm("problem.UNAVAILABLE");
  expect(text()).not.toContain("USD");
  await press("shell.retry");
  await screen.findByText("1,670.62 USD");
  gateway.call.mockRejectedValueOnce(new WalletFailure("NOT_FOUND"));
  await press("assets.refresh");
  expect(await see("problem.NOT_FOUND")).toBeVisible();
});

test("充值：电汇资料逐项可复制，结果有反馈，失败时请客户手动复制", async () => {
  const written = vi.fn<(text: string) => Promise<void>>(async () => {});
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: written },
  });
  open("/deposit");
  await title("page.deposit");
  expect(await see("deposit.sandbox")).toBeVisible();
  const section = within(await screen.findByRole("region", { name: zh("wire.title") }));
  for (const value of Object.values(wire)) expect(section.getByText(value)).toBeVisible();
  expect(section.getByText(zh("wire.referenceWarning"))).toBeVisible();
  expect(section.queryByText(zh("wire.noReference"))).toBeNull();
  for (const [key, value] of [
    ["wire.holder", wire.holderName],
    ["wire.bank", wire.bankName],
    ["wire.bankAddress", wire.bankAddress],
    ["wire.account", wire.accountNumber],
    ["wire.routing", wire.routingNumber],
    ["wire.swift", wire.swiftCode],
    ["wire.reference", wire.reference],
  ] as const) {
    await userEvent.click(button(`${zh("action.copy")} ${zh(key)}`));
    expect(written).toHaveBeenLastCalledWith(value);
  }
  expect(section.getAllByText(zh("copy.done"))).toHaveLength(7);
  written.mockRejectedValueOnce(new Error("denied"));
  await userEvent.click(button(`${zh("action.copy")} ${zh("wire.account")}`));
  expect(await section.findByText(zh("copy.failed"))).toHaveAttribute("role", "status");
  expect(section.getAllByText(zh("copy.done"))).toHaveLength(6);
});

test("充值：先选网络才显示地址，换网络即换资料，最低额与确认数取自服务端", async () => {
  open("/deposit", {}, false);
  await see("chain.choose");
  expect(screen.queryByText(zh("deposit.sandbox"))).toBeNull();
  expect(screen.getAllByRole("radio").some((radio) => (radio as HTMLInputElement).checked)).toBe(
    false,
  );
  for (const chain of chains) expect(text()).not.toContain(chain.address);
  const choose = (rail: MessageKey) =>
    userEvent.click(screen.getByRole("radio", { name: zh(rail) }));
  await choose("rail.TRC20");
  expect(screen.getByText(address)).toBeVisible();
  expect(await see("chain.warning", { network: zh("rail.TRC20") })).toBeVisible();
  expect(screen.getByTitle(zh("chain.qr", { network: zh("rail.TRC20") }))).toBeInTheDocument();
  expect(screen.getByText("1.000000 USDT")).toBeVisible();
  expect(screen.getByText("20")).toBeVisible();
  await choose("rail.ERC20");
  expect(screen.queryByText(address)).toBeNull();
  expect(screen.getByText(checksummed)).toBeVisible();
  // The page comes back from the background with the same network.
  await look(true);
  expect(kept()).not.toContain(checksummed);
  await look(false);
  expect(await screen.findByText(checksummed)).toBeVisible();
  expect(screen.getByRole("radio", { name: zh("rail.ERC20") })).toBeChecked();
});

test("充值：未开放的部分逐项说明，附言为空写明无需填写，不出现任何示例", async () => {
  const { funds, unmount } = open("/assets");
  await screen.findByText("1,670.62 USD");
  funds.instructions = {
    wire: { ...wire, routingNumber: "", swiftCode: wire.swiftCode, reference: "" },
    chains: [chains[1], chains[2], chains[2]] as typeof chains,
  };
  follow("/app#/deposit");
  expect(await see("wire.noReference")).toBeVisible();
  expect(screen.queryByText(zh("wire.referenceWarning"))).toBeNull();
  expect(screen.getByText(zh("wire.routing")).nextSibling).toHaveTextContent(zh("shell.notOpen"));
  // Two answers for one network contradict each other.
  const closed = (name: MessageKey) =>
    screen.getByRole("radio", { name: `${zh(name)} · ${zh("shell.notOpen")}` });
  expect(closed("rail.ERC20")).toBeDisabled();
  expect(closed("rail.SOL")).toBeDisabled();
  expect(screen.getByRole("radio", { name: zh("rail.TRC20") })).toBeEnabled();
  funds.instructions = {
    wire: { ...wire, swiftCode: "" },
    chains: [],
  };
  follow("/app#/assets");
  await screen.findByText("1,670.62 USD");
  follow("/app#/deposit");
  await waitFor(() =>
    expect(screen.getByText(zh("wire.swift")).nextSibling).toHaveTextContent(zh("shell.notOpen")),
  );
  expect(screen.queryByRole("radio")).toBeNull();
  funds.instructions = { chains: [] };
  follow("/app#/assets");
  await screen.findByText("1,670.62 USD");
  follow("/app#/deposit");
  await waitFor(() => expect(screen.getAllByText(zh("shell.notOpen"))).toHaveLength(2));
  expect(screen.getByRole("main").textContent).not.toMatch(/\d|0x|Example/);
  unmount();
});

test("充值：没有查到资料不说成尚未开放", async () => {
  const { gateway } = open("/account");
  await title("page.account");
  gateway.call.mockRejectedValueOnce(new WalletFailure("NOT_FOUND"));
  follow("/app#/deposit");
  expect(await see("problem.NOT_FOUND")).toBeVisible();
  expect(screen.queryByText(zh("shell.notOpen"))).toBeNull();
});

test("收款方式：只显示脱敏目标，分页取完，焦点到新一页", async () => {
  const { funds } = open("/account");
  funds.size = 2;
  const chain = (tail: string) => ({ chain: { network: "TRC20", address: address + tail } });
  for (const tail of ["1", "2", "3"]) funds.keep(`Wallet ${tail}`, chain(tail));
  const bank = { rail: "USD_ABA", holderName: "Ada Lovelace", bankName: "Example Bank" };
  funds.keep("Payroll", {
    bank: { ...bank, accountNumber: "123456789012", routingNumber: "021000021" },
  });
  await title("page.account");
  await userEvent.click(await screen.findByRole("link", { name: "管理 收款方式" }));
  await title("page.recipients");
  expect(screen.getByRole("link", { current: "page" })).toHaveTextContent(zh("page.account"));
  await screen.findByText("Wallet 1");
  expect(screen.queryByText("Wallet 3")).toBeNull();
  await press("recipients.more");
  await screen.findByText("Wallet 3");
  expect(screen.getAllByRole("list").at(-1)).toHaveFocus();
  expect(screen.queryByRole("button", { name: zh("recipients.more") })).toBeNull();
  expect(screen.getByText("Ada Lovelace · Example Bank")).toBeVisible();
  expect(text()).toContain("****9012");
  expect(text()).toContain(zh("recipients.unverified"));
  expect(kept()).not.toContain("123456789012");
});

test("删除：再按一次才送出，可以取消，删除后重新读取列表并说明", async () => {
  const { funds, asked } = open("/account");
  const row = funds.keep("Old wallet", { chain: { network: "TRC20", address } });
  funds.saved = [{ ...row, verified: true }];
  follow("/app#/recipients");
  await userEvent.click(await screen.findByRole("button", { name: "删除 Old wallet" }));
  expect(text()).not.toContain(zh("recipients.unverified"));
  expect(asked("deleteBeneficiary")).toHaveLength(0);
  expect(screen.getByText(zh("recipients.deleteHint"))).toBeVisible();
  await press("action.cancel");
  expect(button("删除 Old wallet")).toHaveFocus();
  await userEvent.click(button("删除 Old wallet"));
  await userEvent.click(button("确认删除 Old wallet"));
  expect(await see("notice.recipientDeleted")).toBeVisible();
  expect(await see("recipients.empty")).toBeVisible();
  expect(await step("recipients.saved")).toHaveFocus();
  expect(asked("readBeneficiaries")).toHaveLength(2);
});

test("删除：已不存在算作完成，被拒保留原样，结果未知时重新读取列表", async () => {
  const { funds, gateway, asked } = open("/account");
  funds.keep("One", { chain: { network: "TRC20", address } });
  funds.keep("Two", { chain: { network: "TRC20", address: `${address}2` } });
  follow("/app#/recipients");
  const remove = async (name: string) => {
    await userEvent.click(await screen.findByRole("button", { name: `删除 ${name}` }));
    await userEvent.click(button(`确认删除 ${name}`));
  };
  await screen.findByText("One");
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAVAILABLE"));
  await remove("One");
  await alarm("problem.UNAVAILABLE");
  expect(asked("readBeneficiaries")).toHaveLength(1);
  gateway.call.mockRejectedValueOnce(lost);
  await userEvent.click(button("确认删除 One"));
  await alarm("recipients.deleteUnknown");
  await waitFor(() => expect(asked("readBeneficiaries")).toHaveLength(2));
  await screen.findByText("One");
  gateway.call.mockImplementationOnce(async () => {
    funds.saved = funds.saved.filter((row) => row.label !== "One");
    throw new WalletFailure("NOT_FOUND");
  });
  await remove("One");
  expect(await see("notice.recipientDeleted")).toBeVisible();
  await waitFor(() => expect(screen.queryByText("One")).toBeNull());
  expect(screen.getByText("Two")).toBeVisible();
});

test("提交途中按钮不重复送出", async () => {
  const { funds, gateway, asked } = open("/account");
  funds.keep("One", { chain: { network: "TRC20", address } });
  follow("/app#/recipients");
  await userEvent.click(await screen.findByRole("button", { name: "删除 One" }));
  let answer: () => void = () => undefined;
  gateway.call.mockImplementationOnce(
    () => new Promise((_, reject) => (answer = () => reject(new WalletFailure("UNAVAILABLE")))),
  );
  await userEvent.click(button("确认删除 One"));
  await userEvent.click(button("确认删除 One"));
  await press("recipients.new");
  expect(await step("recipients.saved")).toBeVisible();
  expect(asked("deleteBeneficiary")).toHaveLength(1);
  await act(async () => answer());
  await press("recipients.new");
  expect(await step("recipients.new")).toHaveFocus();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("未设资金密码或动态码时引导设置，不给出新增入口；开户未完成时没有入口", async () => {
  open("/recipients", { fundPasswordSet: false, totpEnabled: false });
  await title("page.recipients");
  expect(await see("problem.FUND_PASSWORD_REQUIRED")).toBeVisible();
  expect(screen.getByRole("link", { name: "设置 资金密码" })).toHaveAttribute(
    "href",
    "#/fund-password",
  );
  expect(screen.getByRole("link", { name: "绑定 身份验证器" })).toHaveAttribute(
    "href",
    "#/authenticator",
  );
  expect(screen.queryByRole("button", { name: zh("recipients.new") })).toBeNull();
});

/** As far as the letter that was asked for. */
async function ask() {
  await userEvent.click(await screen.findByRole("button", { name: zh("recipients.new") }));
  await pick("TRC20");
  await type("recipients.label", "Cold wallet");
  await type("recipients.address", address);
  await press("recipients.send");
  await step("sent.title");
}
async function prove(otp = code, password = fundPassword) {
  await type("page.fundPassword", password);
  await type("form.code", otp);
  await press("action.add");
}

test("新增：先指出缺项，发信后核对内容，打开链接即继续，完成后回到列表", async () => {
  const { funds, asked, links } = open("/recipients");
  await userEvent.click(await screen.findByRole("button", { name: zh("recipients.new") }));
  expect(await step("recipients.new")).toHaveFocus();
  await press("recipients.send");
  expect(field("recipients.rail")).toHaveFocus();
  expect(field("recipients.rail")).toHaveAccessibleDescription(zh("form.required"));
  await pick("USD_ABA");
  expect(field("recipients.rail")).toBeValid();
  await type("wire.holder", "Ada Lovelace");
  await pick("TRC20");
  expect(screen.queryByLabelText(zh("wire.holder"))).toBeNull();
  await type("recipients.label", "example.com");
  await type("recipients.address", `${address} `);
  await press("recipients.send");
  expect(field("recipients.label")).toHaveAccessibleDescription(
    `${zh("recipients.labelHint")} ${zh("recipients.labelInvalid")}`,
  );
  expect(asked("sendBeneficiaryMail")).toHaveLength(0);
  await userEvent.clear(field("recipients.label"));
  await type("recipients.label", "Cold wallet");
  await press("recipients.send");
  expect(await step("sent.title")).toHaveFocus();
  expect(asked("sendBeneficiaryMail")[0]?.[1]).toEqual({
    label: "Cold wallet",
    chain: { network: "TRC20", address },
  });
  expect(screen.getByText(address)).toBeVisible();
  expect(await see("recipients.sent", { email: own.email })).toBeVisible();
  // The link was opened in this very tab.
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  expect(links.read()).toBeUndefined();
  expect(window.location.hash).toBe("#/recipients");
  expect(screen.getByText("Cold wallet")).toBeVisible();
  await prove();
  expect(await see("notice.recipientAdded")).toBeVisible();
  expect(await step("recipients.saved")).toBeVisible();
  expect(await screen.findByText("Cold wallet")).toBeVisible();
  for (const value of [fundPassword, funds.token, address]) expect(kept()).not.toContain(value);
});

test("资金密码与动态码每次提交后即清空，被拒后重新填写，令牌仍可用", async () => {
  const { funds } = open("/recipients");
  await ask();
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  await prove("000000");
  await alarm("problem.OTP_INVALID");
  expect(field("page.fundPassword").value).toBe("");
  expect(field("form.code").value).toBe("");
  // Nor do they come back with the page.
  await look(true);
  await look(false);
  await step("recipients.confirm");
  expect(field("page.fundPassword").value).toBe("");
  await prove();
  expect(await see("notice.recipientAdded")).toBeVisible();
});

test("新标签页：原页面已关闭时重新填写同一目标，不一致则须重新发信", async () => {
  const { funds, handlers, asked } = open("/account");
  await title("page.account");
  const target = { label: "Cold wallet", chain: { network: "TRC20", address } };
  handlers.sendBeneficiaryMail(target);
  follow(`/app#/recipients?token=${funds.token}`);
  await waitFor(() => expect(screen.getByText(zh("recipients.again"))).toBeVisible(), {
    timeout: 3000,
  });
  await pick("TRC20");
  await type("recipients.label", "Cold wallet");
  await type("recipients.address", address.replace("T", "U"));
  await prove();
  await step("sent.title");
  await alarm("problem.TOKEN_INVALID");
  expect(await see("recipients.tokenHint")).toBeVisible();
  // Every field is still there to be corrected.
  await press("action.change");
  expect(await step("recipients.new")).toHaveFocus();
  expect(field("recipients.rail").value).toBe("TRC20");
  await userEvent.clear(field("recipients.address"));
  await type("recipients.address", address);
  await press("recipients.send");
  await step("sent.title");
  expect(screen.queryByText(zh("recipients.tokenHint"))).toBeNull();
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  await prove();
  expect(await see("notice.recipientAdded")).toBeVisible();
  const numbers = asked("addBeneficiary").map(
    ([, input]) => (input as { clientBeneficiaryId: string }).clientBeneficiaryId,
  );
  expect(new Set(numbers).size).toBe(1);
});

test("新标签页：原页面还在等待时交回令牌，本页说明可以关闭", async () => {
  class Waiting {
    onmessage: ((event: { data: unknown }) => void) | undefined;
    readonly name: string;
    constructor(name: string) {
      this.name = name;
    }
    postMessage(data: { id: string }) {
      if (this.name.includes("recipient")) this.onmessage?.({ data: { taken: data.id } });
    }
    close() {}
  }
  vi.stubGlobal("BroadcastChannel", Waiting);
  open(`/recipients?token=${token}`);
  await title("page.recipients");
  expect(await see("notice.handedOver")).toBeVisible();
  expect(await step("recipients.saved")).toBeVisible();
  vi.unstubAllGlobals();
});

test("新标签页：原页面在后台时也接收令牌，切回来即可继续", async () => {
  const waiting: ((event: { data: unknown }) => void)[] = [];
  const said = vi.fn();
  vi.stubGlobal(
    "BroadcastChannel",
    class {
      readonly name: string;
      constructor(name: string) {
        this.name = name;
      }
      set onmessage(heard: (event: { data: unknown }) => void) {
        if (this.name.includes("recipient")) waiting.push(heard);
      }
      postMessage(data: unknown) {
        if (this.name.includes("recipient")) said(data);
      }
      close() {}
    },
  );
  const { funds, asked } = open("/recipients");
  await screen.findByText(zh("recipients.empty"));
  await press("recipients.new");
  await pick("TRC20");
  await type("recipients.label", "Cold wallet");
  await type("recipients.address", address);
  await press("recipients.send");
  await step("sent.title");
  await look(true);
  expect(document.body.textContent).not.toContain(address);
  act(() => {
    for (const heard of waiting) heard({ data: { id: "1", uid: own.uid, token: funds.token } });
  });
  expect(said).toHaveBeenCalledWith({ taken: "1" });
  await look(false);
  await step("recipients.confirm");
  expect(screen.getByText(address)).toBeVisible();
  await prove();
  expect(await see("notice.recipientAdded")).toBeVisible();
  expect(asked("sendBeneficiaryMail")).toHaveLength(1);
  vi.unstubAllGlobals();
});

test("未登录打开链接时先登录，再继续；开户未完成的账户不采用", async () => {
  window.history.replaceState(null, "", `/app#/recipients?token=${token}`);
  const { handlers } = fundsServer((name) => new WalletFailure(name));
  const gateway = gatewayOf(null, { ...handlers, signIn: () => own });
  const { unmount } = render(<WalletApp gateway={gateway} links={linksOf()} />);
  await title("page.signIn");
  expect(await see("link.signIn")).toBeVisible();
  await type("form.email", own.email);
  await type("form.password", "correct horse");
  await press("action.signIn");
  await title("page.recipients");
  await waitFor(() => expect(screen.getByText(zh("recipients.again"))).toBeVisible(), {
    timeout: 3000,
  });
  unmount();
  window.history.replaceState(null, "", `/app#/recipients?token=${token}`);
  const closed = gatewayOf(
    { ...own, kycStatus: "PENDING_INTERNAL" },
    { readKyc: () => Promise.reject(new WalletFailure("NOT_FOUND")) },
  );
  render(<WalletApp gateway={closed} links={linksOf()} />);
  await title("page.onboarding");
});

test("发信结果未知也进入等待，可以重发；取消、离开、退出都清除目标", async () => {
  const { gateway, asked } = open("/recipients");
  await userEvent.click(await screen.findByRole("button", { name: zh("recipients.new") }));
  await pick("SOL");
  await type("recipients.label", "Cold wallet");
  await type("recipients.address", address);
  gateway.call.mockRejectedValueOnce(lost);
  await press("recipients.send");
  await step("sent.title");
  await alarm("sent.unknown");
  await press("recipients.send");
  expect(await see("recipients.sent", { email: own.email })).toBeVisible();
  expect(asked("sendBeneficiaryMail")).toHaveLength(2);
  await press("action.cancel");
  expect(await step("recipients.saved")).toHaveFocus();
  expect(kept()).not.toContain(address);
  await ask();
  follow("/app#/account");
  await title("page.account");
  follow("/app#/recipients");
  await step("recipients.saved");
  await userEvent.click(await screen.findByRole("button", { name: zh("recipients.new") }));
  expect(field("recipients.rail").value).toBe("");
  await press("action.cancel");
  await ask();
  await press("action.signOut");
  await title("page.signIn");
  expect(kept()).not.toContain(address);
});

test("取消与修改在提交途中不起作用", async () => {
  const { gateway, funds } = open("/recipients");
  await ask();
  let answer: () => void = () => undefined;
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  gateway.call.mockImplementationOnce(
    () => new Promise((_, reject) => (answer = () => reject(new WalletFailure("UNAVAILABLE")))),
  );
  await prove();
  await press("action.change");
  await press("action.cancel");
  expect(await step("recipients.confirm")).toBeVisible();
  await act(async () => answer());
  await alarm("problem.UNAVAILABLE");
});

test("答复丢失：查到原来那条即完成；查不到时说明可能仍在处理，可用同一编号再提交", async () => {
  const { gateway, funds, asked } = open("/recipients");
  await ask();
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  gateway.call.mockRejectedValueOnce(lost);
  await prove();
  await alarm("recipients.unknown");
  expect(screen.getByText(address)).toBeVisible();
  expect(asked("addBeneficiary")).toHaveLength(1);
  await prove();
  expect(await see("notice.recipientAdded")).toBeVisible();
  const numbers = asked("addBeneficiary").map(
    ([, input]) => (input as { clientBeneficiaryId: string }).clientBeneficiaryId,
  );
  expect(numbers[1]).toBe(numbers[0]);
});

test("离开输入框即显示整理后的写法，随后按这个写法发送", async () => {
  const { asked } = open("/recipients");
  await userEvent.click(await screen.findByRole("button", { name: zh("recipients.new") }));
  await pick("USD_SWIFT");
  for (const [key, typed, shown] of [
    ["recipients.label", " Payroll ", "Payroll"],
    ["wire.holder", " Ada  Lovelace", "Ada Lovelace"],
    ["wire.bank", "Example Bank", "Example Bank"],
    ["wire.account", "hk00 1234 5678", "HK0012345678"],
    ["wire.swift", "exmp hk hh", "EXMPHKHH"],
  ] as const) {
    await type(key, typed);
    await userEvent.tab();
    expect(field(key).value).toBe(shown);
  }
  // It is the page that keeps it, not only the field.
  await look(true);
  await look(false);
  expect(field("wire.account").value).toBe("HK0012345678");
  await press("recipients.send");
  await step("sent.title");
  expect(asked("sendBeneficiaryMail")[0]?.[1]).toMatchObject({
    bank: { accountNumber: "HK0012345678", swiftCode: "EXMPHKHH", holderName: "Ada Lovelace" },
  });
});

test("编号已有记录却查不到：保留内容，给出客服邮箱，可以再查", async () => {
  const { gateway, funds, handlers, asked } = open("/recipients");
  await ask();
  follow(`/app#/recipients?token=${funds.token}`);
  await step("recipients.confirm");
  gateway.call.mockRejectedValueOnce(new WalletFailure("CONFLICT"));
  await prove();
  await alarm("recipients.stuck");
  expect(screen.getByRole("alert")).toHaveTextContent(brand.supportEmail);
  expect(screen.getByText(address)).toBeVisible();
  await press("recipients.lookup");
  await alarm("recipients.stuck");
  const [, sent] = asked("addBeneficiary")[0] ?? [];
  handlers.addBeneficiary(sent as Parameters<typeof handlers.addBeneficiary>[0]);
  await press("recipients.lookup");
  expect(await see("notice.recipientEarlier")).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("recipients.lookup") })).toBeNull();
  expect(asked("addBeneficiary")).toHaveLength(1);
  // The list to check stands next to what was typed, and cannot be changed from here.
  const list = within(screen.getByRole("region", { name: zh("recipients.saved") }));
  expect(await list.findByText(/\*{4}tDeC/)).toBeVisible();
  expect(list.queryByRole("button")).toBeNull();
  expect(await step("recipients.confirm")).toBeVisible();
  expect(screen.getByText(address)).toBeVisible();
  await prove();
  // The letter was good for the request before.
  await alarm("problem.TOKEN_INVALID");
  expect(screen.queryByRole("region", { name: zh("recipients.saved") })).toBeNull();
});

test("收款方式：没有查到列表时照实说明，不说成还没有保存", async () => {
  const { gateway } = open("/account");
  await title("page.account");
  gateway.call.mockRejectedValueOnce(new WalletFailure("NOT_FOUND"));
  follow("/app#/recipients");
  expect(await see("problem.NOT_FOUND")).toBeVisible();
  expect(screen.queryByText(zh("recipients.empty"))).toBeNull();
});
