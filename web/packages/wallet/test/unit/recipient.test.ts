import type { Rail } from "@lpmm/contracts/wallet";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { type Input, refusalOf } from "../../src/api";
import { clean, flaw } from "../../src/fields";
import { createRecipient, fieldsOf, wantedOf } from "../../src/recipient";
import { WalletFailure } from "../../src/session";
import { address, checksummed, code, fundPassword, fundsServer } from "../funds";
import { account, gatewayOf, token } from "../sample";

/** The tabs of one browser. Every message arrives at once, but never at its sender. */
const tabs = new Set<Channel>();
class Channel {
  onmessage: ((event: { data: unknown }) => void) | undefined;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    tabs.add(this);
  }
  postMessage(data: unknown) {
    for (const tab of [...tabs])
      if (tab !== this && tab.name === this.name) tab.onmessage?.({ data });
  }
  close() {
    tabs.delete(this);
  }
}
beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("BroadcastChannel", Channel);
});
afterEach(() => {
  tabs.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const secrets = { fundPassword, otp: code };
const typed = { label: "Cold wallet", "TRC20.address": address };
const wanted = wantedOf("TRC20", typed);
const other = wantedOf("TRC20", { ...typed, label: "Other" });
const lost = new TypeError("lost");
const refuse = (name: ConstructorParameters<typeof WalletFailure>[0]) => new WalletFailure(name);

function start(uid: string | undefined = account.uid) {
  const { funds, handlers } = fundsServer(refuse);
  const gateway = gatewayOf(account, handlers);
  const handed = vi.fn();
  const recipient = createRecipient(gateway, handed);
  recipient.own(uid);
  const stop = recipient.listen();
  const inputs = () =>
    gateway.call.mock.calls
      .filter(([name]) => name === "addBeneficiary")
      .map(([, input]) => input as Input<"addBeneficiary">);
  /** As far as the token of the letter. */
  async function confirmed(target = wanted) {
    recipient.open();
    await recipient.mail(target, account);
    recipient.receive(funds.token);
  }
  /** The next answer is lost, whether or not the server has done what was asked. */
  const lose = (done: boolean) =>
    gateway.call.mockImplementationOnce(async (_, input) => {
      if (done) handlers.addBeneficiary(input as Input<"addBeneficiary">);
      throw lost;
    });
  return { recipient, gateway, funds, handlers, handed, stop, inputs, confirmed, lose };
}

test("各渠道只问自己的字段，按契约判断，去掉空格，账号转大写", () => {
  const judge = (rail: Rail, name: string, text: string) => {
    const field = fieldsOf(rail).find((row) => row.name === name);
    if (!field) throw new Error(name);
    const value = clean(field, text);
    return [value, flaw(field, () => value, undefined)];
  };
  for (const [rail, name, text, value, wrong] of [
    ["USD_ABA", "label", " 工资 ", "工资", undefined],
    ["USD_ABA", "label", "example.com", "example.com", "recipients.labelInvalid"],
    ["USD_ABA", "USD_ABA.holderName", " Ada  L ", "Ada L", undefined],
    ["USD_ABA", "USD_ABA.holderName", "a".repeat(201), "a".repeat(201), "form.textInvalid"],
    ["USD_ABA", "USD_ABA.bankName", "a".repeat(201), "a".repeat(201), "form.textInvalid"],
    ["USD_ABA", "USD_ABA.accountNumber", "hk 5678 90", "HK567890", undefined],
    ["USD_ABA", "USD_ABA.accountNumber", "1234-5678", "1234-5678", "recipients.accountInvalid"],
    ["USD_ABA", "USD_ABA.accountNumber", "12", "12", "recipients.accountInvalid"],
    ["USD_ABA", "USD_ABA.routingNumber", "021 000 021", "021000021", undefined],
    ["USD_ABA", "USD_ABA.routingNumber", "02100002", "02100002", "recipients.routingInvalid"],
    ["USD_SWIFT", "USD_SWIFT.swiftCode", "exmpus33", "EXMPUS33", undefined],
    ["USD_SWIFT", "USD_SWIFT.swiftCode", "EXMP", "EXMP", "recipients.swiftInvalid"],
    ["ERC20", "ERC20.address", ` ${checksummed}`, checksummed, undefined],
    ["USD_ABA", "USD_ABA.bankName", "www.example.test", "www.example.test", "form.textInvalid"],
    [
      "ERC20",
      "ERC20.address",
      checksummed.toLowerCase(),
      checksummed.toLowerCase(),
      "recipients.addressInvalid",
    ],
    ["SOL", "SOL.address", "0x1", "0x1", "recipients.addressInvalid"],
    ["SOL", "SOL.address", "", "", "form.required"],
  ] as const)
    expect(judge(rail, name, text), `${name} ${text}`).toEqual([value, wrong]);
  expect(fieldsOf("USD_SWIFT").map(({ name }) => name)).toEqual([
    "label",
    "USD_SWIFT.holderName",
    "USD_SWIFT.bankName",
    "USD_SWIFT.accountNumber",
    "USD_SWIFT.swiftCode",
  ]);
});

test("请求只带所选渠道的字段，别的渠道填过的内容不会混入", () => {
  const values = {
    label: "Payroll",
    "USD_ABA.holderName": "Ada Lovelace",
    "USD_ABA.bankName": "Example Bank",
    "USD_ABA.accountNumber": "123456789012",
    "USD_ABA.routingNumber": "021000021",
    "USD_SWIFT.swiftCode": "EXMPUS33",
    "TRC20.address": address,
  };
  expect(wantedOf("USD_ABA", values)).toEqual({
    rail: "USD_ABA",
    values: Object.fromEntries(Object.entries(values).slice(0, 5)),
    request: {
      label: "Payroll",
      bank: {
        rail: "USD_ABA",
        holderName: "Ada Lovelace",
        bankName: "Example Bank",
        accountNumber: "123456789012",
        routingNumber: "021000021",
      },
    },
  });
  expect(wantedOf("TRC20", values).request).toEqual({
    label: "Payroll",
    chain: { network: "TRC20", address },
  });
});

test("新标签页把令牌经内存交回等待中的原页面，自己不再保留", async () => {
  const before = start();
  const after = start();
  before.recipient.open();
  await before.recipient.mail(wanted, account);
  after.recipient.receive(token);
  expect(before.recipient.read()).toMatchObject({ wanted, token });
  expect(after.recipient.read()).toEqual({
    open: false,
    asking: false,
    stuck: false,
    compare: false,
    wanted: undefined,
    token: undefined,
  });
  expect(after.handed).toHaveBeenCalledOnce();
  expect(before.handed).not.toHaveBeenCalled();
  vi.advanceTimersByTime(5000);
  expect(after.recipient.read().open).toBe(false);
  expect(JSON.stringify({ ...localStorage, ...sessionStorage })).not.toContain(token);
});

test("另一位客户、没有在等待的页面与不合格式的令牌都不接收，稍后改为重新填写", async () => {
  const stranger = start("U0002");
  await stranger.recipient.mail(wanted, account);
  const idle = start();
  const after = start();
  after.recipient.receive(token);
  expect(after.recipient.read()).toMatchObject({ open: true, asking: true, token });
  vi.advanceTimersByTime(999);
  expect(after.recipient.read().asking).toBe(true);
  vi.advanceTimersByTime(1);
  expect(after.recipient.read()).toMatchObject({ open: true, asking: false, token });
  expect(stranger.recipient.read().token).toBeUndefined();
  expect(idle.recipient.read().open).toBe(false);
  // Somebody answers after all, or answers another tab.
  const channel = new Channel("lpmm:recipient:wallet");
  channel.postMessage({ taken: "another" });
  expect(after.recipient.read().token).toBe(token);
  expect(after.handed).not.toHaveBeenCalled();
  const waiting = start();
  await waiting.recipient.mail(wanted, account);
  channel.postMessage({ id: "1", uid: account.uid, token: "short" });
  expect(waiting.recipient.read().token).toBeUndefined();
});

test("同一标签页打开链接时直接采用；没有广播通道或已停止监听时改为重新填写", async () => {
  const same = start();
  await same.recipient.mail(wanted, account);
  same.recipient.receive(token);
  expect(same.recipient.read()).toMatchObject({ wanted, token, asking: false });
  const stopped = start();
  stopped.stop();
  expect(tabs.size).toBe(1);
  stopped.recipient.receive(token);
  expect(stopped.recipient.read()).toMatchObject({ asking: false, token });
  vi.stubGlobal("BroadcastChannel", undefined);
  const alone = start();
  alone.recipient.receive(token);
  expect(alone.recipient.read()).toMatchObject({ asking: false, token });
  alone.stop();
});

test("换人即清空，同一客户不受影响；询问途中清空后不再理会答复与时限", () => {
  const { recipient, handed } = start();
  recipient.receive(token);
  recipient.own(account.uid);
  expect(recipient.read().token).toBe(token);
  recipient.own("U0002");
  expect(recipient.read()).toMatchObject({ open: false, asking: false, token: undefined });
  const seen = vi.fn();
  const quiet = recipient.subscribe(seen);
  vi.advanceTimersByTime(5000);
  expect(seen).not.toHaveBeenCalled();
  recipient.open();
  expect(seen).toHaveBeenCalledOnce();
  quiet();
  recipient.clear();
  expect(seen).toHaveBeenCalledOnce();
  expect(handed).not.toHaveBeenCalled();
});

test("发信被拒时留在填写页，结果未知时也等待邮件；晚到的答复不落到下一位", async () => {
  const { recipient, gateway } = start();
  gateway.call.mockRejectedValueOnce(refuse("RATE_LIMITED"));
  await expect(recipient.mail(wanted, account)).rejects.toMatchObject({ code: "RATE_LIMITED" });
  expect(recipient.read().wanted).toBeUndefined();
  gateway.call.mockRejectedValueOnce(lost);
  await expect(recipient.mail(wanted, account)).rejects.toBe(lost);
  expect(recipient.read().wanted).toBe(wanted);
  recipient.edit();
  expect(recipient.read().wanted).toBeUndefined();
  for (const failing of [false, true]) {
    gateway.call.mockImplementationOnce(async () => {
      recipient.clear();
      if (failing) throw lost;
      return { resendAt: "2026-12-24T00:00:00.000Z" };
    });
    await recipient.mail(wanted, account).catch(() => undefined);
    expect(recipient.read().wanted).toBeUndefined();
  }
});

test("新增：编号、目标与令牌一并送出，成功后清空，下一次换新编号", async () => {
  const { recipient, funds, inputs, confirmed } = start();
  await confirmed();
  expect(await recipient.add(wanted, secrets, account)).toBe("added");
  expect(inputs()).toEqual([
    {
      ...wanted.request,
      clientBeneficiaryId: expect.stringMatching(/^[0-9a-f-]{36}$/),
      fundPassword,
      otp: code,
      mailToken: funds.token,
    },
  ]);
  expect(recipient.read()).toMatchObject({ open: false, wanted: undefined, token: undefined });
  const next = wantedOf("ERC20", { label: "Next", "ERC20.address": checksummed });
  await confirmed(next);
  expect(await recipient.add(next, secrets, account)).toBe("added");
  const [first, second] = inputs();
  expect(second?.clientBeneficiaryId).not.toBe(first?.clientBeneficiaryId);
  expect(funds.saved).toHaveLength(2);
});

test("任何拒绝都不换编号，改了内容也沿用；链接无效时须重新发信，其他拒绝保留令牌", async () => {
  const { recipient, funds, inputs, confirmed, gateway } = start();
  await confirmed();
  const wrong = { fundPassword: "wrong", otp: "000000" };
  for (const [with_, name] of [
    [wrong, "OTP_INVALID"],
    [{ ...wrong, otp: code }, "FUND_PASSWORD_INVALID"],
  ] as const) {
    await expect(recipient.add(wanted, with_, account)).rejects.toMatchObject({ code: name });
    expect(recipient.read()).toMatchObject({ wanted, token: funds.token });
  }
  gateway.call.mockRejectedValueOnce(refuse("RATE_LIMITED"));
  await expect(recipient.add(wanted, secrets, account)).rejects.toBeInstanceOf(WalletFailure);
  // Another target than the letter names.
  const changed = wantedOf("TRC20", { label: "x", "TRC20.address": address.replace("T", "U") });
  const refused = recipient.add(changed, secrets, account);
  await expect(refused).rejects.toMatchObject({ code: "TOKEN_INVALID" });
  expect(recipient.read()).toMatchObject({ wanted: changed, token: undefined });
  await confirmed();
  expect(await recipient.add(wanted, secrets, account)).toBe("added");
  expect(new Set(inputs().map((input) => input.clientBeneficiaryId)).size).toBe(1);
  expect(gateway.call.mock.calls.some(([name]) => name === "lookupBeneficiary")).toBe(false);
});

test("答复丢失：先按编号查，查到即完成，查不到保留内容并沿用编号再次提交", async () => {
  const { recipient, funds, inputs, confirmed, lose } = start();
  await confirmed();
  lose(true);
  expect(await recipient.add(wanted, secrets, account)).toBe("found");
  expect(recipient.read().open).toBe(false);
  const next = wantedOf("SOL", { label: "Next", "SOL.address": address });
  await confirmed(next);
  lose(false);
  await expect(recipient.add(next, secrets, account)).rejects.toBe(lost);
  expect(recipient.read()).toMatchObject({ wanted: next, token: funds.token });
  // Given up here, and taken up again: the first request may still be under way.
  recipient.clear();
  await confirmed(next);
  expect(await recipient.add(next, secrets, account)).toBe("added");
  const [, second, third] = inputs().map((input) => input.clientBeneficiaryId);
  expect(third).toBe(second);
  expect(funds.saved).toHaveLength(2);
});

test("迟到落库的首次请求不会变成两条：同编号再次提交答冲突，先说明原来那条，再用新编号", async () => {
  const { recipient, funds, handlers, inputs, confirmed, lose } = start();
  await confirmed();
  const first = funds.token;
  lose(false);
  await expect(recipient.add(wanted, secrets, account)).rejects.toBe(lost);
  await confirmed(other);
  // The first one arrives only now.
  const sent = inputs()[0] as Input<"addBeneficiary">;
  handlers.addBeneficiary({ ...sent, mailToken: first });
  expect(await recipient.add(other, secrets, account)).toBe("earlier");
  expect(recipient.read()).toMatchObject({ wanted: other, token: funds.token });
  expect(funds.saved.map((row) => row.label)).toEqual(["Cold wallet"]);
  await expect(recipient.add(other, secrets, account)).rejects.toMatchObject({
    code: "BENEFICIARY_EXISTS",
  });
  const numbers = inputs().map((input) => input.clientBeneficiaryId);
  expect(numbers[1]).toBe(numbers[0]);
  expect(numbers[2]).not.toBe(numbers[0]);
});

const bankOf = (part: Record<string, string> = {}, rail: "USD_ABA" | "USD_SWIFT" = "USD_ABA") =>
  wantedOf(rail, {
    label: "Payroll",
    [`${rail}.holderName`]: "Ada Lovelace",
    [`${rail}.bankName`]: "Example Bank",
    [`${rail}.accountNumber`]: "120045678",
    "USD_ABA.routingNumber": "021000021",
    "USD_SWIFT.swiftCode": "EXMPUS33",
    ...part,
  });
test.each([
  ["较早一笔晚落库，本次没有送到", false],
  ["较早一笔已落库，本次答冲突但答复丢失", true],
])("按编号查到的不是本次填写的：%s", async (_, arrived) => {
  const first = bankOf();
  for (const next of [
    wanted,
    bankOf({}, "USD_SWIFT"),
    bankOf({ label: "Rent" }),
    bankOf({ "USD_ABA.holderName": "Ada Byron" }),
    bankOf({ "USD_ABA.bankName": "Other Bank" }),
    bankOf({ "USD_ABA.accountNumber": "120045679" }),
    // The record shows neither of these two.
    bankOf({ "USD_ABA.accountNumber": "210045678" }),
    bankOf({ "USD_ABA.routingNumber": "011000015" }),
  ]) {
    const { recipient, gateway, funds, handlers, inputs, confirmed, lose } = start();
    await confirmed(first);
    const mailToken = funds.token;
    lose(false);
    await expect(recipient.add(first, secrets, account)).rejects.toBe(lost);
    recipient.edit();
    await confirmed(next);
    gateway.call.mockImplementationOnce(async (_name, input) => {
      handlers.addBeneficiary({ ...(inputs()[0] as Input<"addBeneficiary">), mailToken });
      if (arrived)
        expect(() => handlers.addBeneficiary(input as Input<"addBeneficiary">)).toThrow("CONFLICT");
      throw lost;
    });
    expect(await recipient.add(next, secrets, account)).toBe("earlier");
    expect(recipient.read()).toMatchObject({ open: true, wanted: next, token: funds.token });
    expect(funds.saved).toHaveLength(1);
    await recipient.add(next, secrets, account).catch(() => undefined);
    const numbers = inputs().map((input) => input.clientBeneficiaryId);
    expect(numbers[1]).toBe(numbers[0]);
    expect(numbers[2]).not.toBe(numbers[0]);
  }
});

test("明确被拒的不算提交过；同一内容此前结果未知的仍要算", async () => {
  const typo = bankOf({ "USD_ABA.accountNumber": "210045678" });
  const next = bankOf();
  for (const [unknown, outcome] of [
    [false, "found"],
    [true, "earlier"],
  ] as const) {
    const { recipient, funds, confirmed, lose } = start();
    await confirmed(typo);
    if (unknown) {
      lose(false);
      await expect(recipient.add(typo, secrets, account)).rejects.toBe(lost);
    }
    const refused = recipient.add(typo, { ...secrets, otp: "000000" }, account);
    await expect(refused).rejects.toMatchObject({ code: "OTP_INVALID" });
    recipient.edit();
    await confirmed(next);
    lose(true);
    expect(await recipient.add(next, secrets, account)).toBe(outcome);
    expect(recipient.read().compare).toBe(unknown);
    expect(funds.saved).toHaveLength(1);
    // The list is read afresh after every answer.
    const again = recipient.add(next, secrets, account);
    expect(recipient.read().compare).toBe(false);
    await again.catch(() => undefined);
  }
});

test("改过内容又改回来，查到的正是本次填写的；答冲突或看不出尾号时不算已保存", async () => {
  const { recipient, gateway, handlers, funds, confirmed, lose } = start();
  for (const target of [wanted, other]) {
    await confirmed(target);
    lose(false);
    await expect(recipient.add(target, secrets, account)).rejects.toBe(lost);
  }
  await confirmed();
  lose(true);
  expect(await recipient.add(wanted, secrets, account)).toBe("found");
  const next = bankOf();
  const keep = (input: unknown) => handlers.addBeneficiary(input as Input<"addBeneficiary">);
  await confirmed(next);
  gateway.call.mockImplementationOnce(async (_, input) => {
    keep(input);
    throw refuse("CONFLICT");
  });
  expect(await recipient.add(next, secrets, account)).toBe("earlier");
  funds.saved = [];
  await confirmed(next);
  gateway.call.mockImplementationOnce(async (_, input) => {
    funds.saved = [{ ...keep(input), displayTarget: "****" }];
    throw lost;
  });
  expect(await recipient.add(next, secrets, account)).toBe("earlier");
});

test("冲突而又查不到原来那条：不算被拒，保留编号与内容，可以再查，查到后才换编号", async () => {
  const { recipient, gateway, handlers, inputs, confirmed } = start();
  await confirmed();
  const stuck = async () => {
    gateway.call.mockRejectedValueOnce(refuse("CONFLICT"));
    const failed = recipient.add(wanted, secrets, account);
    await expect(failed).rejects.not.toBeInstanceOf(WalletFailure);
    expect(recipient.read()).toMatchObject({ stuck: true, wanted });
  };
  await stuck();
  await expect(recipient.find(account)).rejects.not.toBeInstanceOf(WalletFailure);
  gateway.call.mockRejectedValueOnce(refuse("UNAVAILABLE"));
  await expect(recipient.find(account)).rejects.toMatchObject({ code: "UNAVAILABLE" });
  expect(recipient.read().stuck).toBe(true);
  // Another try is another answer.
  gateway.call.mockRejectedValueOnce(refuse("OTP_INVALID"));
  await expect(recipient.add(wanted, secrets, account)).rejects.toBeInstanceOf(WalletFailure);
  expect(recipient.read().stuck).toBe(false);
  await stuck();
  handlers.addBeneficiary(inputs()[0] as Input<"addBeneficiary">);
  expect(await recipient.find(account)).toBe("earlier");
  expect(recipient.read()).toMatchObject({ stuck: false, wanted });
  await recipient.add(other, secrets, account).catch(() => undefined);
  const numbers = inputs().map((input) => input.clientBeneficiaryId);
  expect(new Set(numbers.slice(0, 3)).size).toBe(1);
  expect(numbers[3]).not.toBe(numbers[0]);
});

test("再查的答复晚到时不改动下一位客户的页面", async () => {
  const { recipient, gateway, confirmed } = start();
  await confirmed();
  gateway.call.mockRejectedValueOnce(refuse("CONFLICT"));
  await recipient.add(wanted, secrets, account).catch(() => undefined);
  gateway.call.mockImplementationOnce(async () => {
    recipient.own("U0002");
    return {};
  });
  const seen = vi.fn();
  recipient.subscribe(seen);
  await recipient.find(account);
  // Only the change of hands itself.
  expect(seen).toHaveBeenCalledOnce();
});

test("保存后已被删除的，重放与查询都如实说明", async () => {
  const { recipient, gateway, handlers, funds, confirmed } = start();
  await confirmed();
  gateway.call.mockImplementationOnce(async (_, input) => {
    const { beneficiaryId } = handlers.addBeneficiary(input as Input<"addBeneficiary">);
    handlers.deleteBeneficiary({ beneficiaryId });
    throw lost;
  });
  expect(await recipient.add(wanted, secrets, account)).toBe("gone");
  expect(funds.saved[0]?.deletedAt).toBeDefined();
  expect(recipient.read().open).toBe(false);
});

test("提交途中换了客户：晚到的答复不改动页面，编号不留给下一位", async () => {
  const { recipient, gateway, funds, handlers, inputs, confirmed } = start();
  for (const outcome of ["done", "refused", "lost"] as const) {
    await confirmed();
    gateway.call.mockImplementationOnce(async (_, input) => {
      recipient.own(`U${outcome}`);
      recipient.open();
      if (outcome === "refused") throw refuse("TOKEN_INVALID");
      const saved = handlers.addBeneficiary(input as Input<"addBeneficiary">);
      handlers.deleteBeneficiary({ beneficiaryId: saved.beneficiaryId });
      if (outcome === "lost") throw lost;
      return saved;
    });
    await recipient.add(wanted, secrets, account).catch(() => undefined);
    expect(recipient.read(), outcome).toMatchObject({ open: true, wanted: undefined });
    recipient.clear();
  }
  expect(new Set(inputs().map((input) => input.clientBeneficiaryId)).size).toBe(3);
  expect(funds.saved).toHaveLength(2);
});

test("离开后才得知原来那次已保存，下一次仍换新编号", async () => {
  const { recipient, gateway, handlers, inputs, confirmed } = start();
  await confirmed();
  gateway.call.mockImplementationOnce(async (_, input) => {
    handlers.addBeneficiary(input as Input<"addBeneficiary">);
    recipient.clear();
    throw lost;
  });
  await expect(recipient.add(wanted, secrets, account)).rejects.toThrow("lookup");
  const next = wantedOf("SOL", { label: "Next", "SOL.address": address });
  await confirmed(next);
  expect(await recipient.add(next, secrets, account)).toBe("added");
  const [first, second] = inputs().map((input) => input.clientBeneficiaryId);
  expect(second).not.toBe(first);
});

test("离开后才收到拒绝：此前有未知提交时算结果未知，没有才算被拒", async () => {
  const { recipient, gateway, confirmed } = start();
  const leave = (name: "OTP_INVALID" | "CONFLICT") => {
    gateway.call.mockImplementationOnce(async () => {
      recipient.clear();
      throw refuse(name);
    });
    return recipient.add(wanted, secrets, account).catch((error) => refusalOf(error)?.code);
  };
  await confirmed();
  expect(await leave("OTP_INVALID")).toBe("OTP_INVALID");
  await confirmed();
  expect(await leave("CONFLICT")).toBeUndefined();
  await confirmed();
  gateway.call.mockRejectedValueOnce(lost);
  await expect(recipient.add(wanted, secrets, account)).rejects.toThrow();
  expect(await leave("OTP_INVALID")).toBeUndefined();
});

test("上一位客户晚到的成功不影响下一位正在使用的编号", async () => {
  const { recipient, gateway, funds, handlers, inputs, confirmed } = start();
  await confirmed();
  let answer: () => void = () => undefined;
  gateway.call.mockImplementationOnce(
    (_, input) =>
      new Promise((resolve) => {
        answer = () => resolve(handlers.addBeneficiary(input as Input<"addBeneficiary">));
      }),
  );
  const first = recipient.add(wanted, secrets, account);
  recipient.own("U0002");
  await confirmed(other);
  const wrong = recipient.add(other, { ...secrets, otp: "000000" }, account);
  await expect(wrong).rejects.toBeInstanceOf(WalletFailure);
  answer();
  await first;
  await recipient.add(other, secrets, account).catch(() => undefined);
  const [, second, third] = inputs().map((input) => input.clientBeneficiaryId);
  expect(third).toBe(second);
  expect(funds.saved).toHaveLength(1);
});

test("内容没变却答冲突：编号下是别的一条，即使看起来一样也不冒认", async () => {
  const { recipient, gateway, handlers, inputs, confirmed, lose } = start();
  await confirmed();
  lose(false);
  await expect(recipient.add(wanted, secrets, account)).rejects.toBe(lost);
  handlers.addBeneficiary(inputs()[0] as Input<"addBeneficiary">);
  gateway.call.mockRejectedValueOnce(refuse("CONFLICT"));
  expect(await recipient.add(wanted, secrets, account)).toBe("earlier");
});

test("此前有过结果未知的提交时，被拒也先查原编号：查到就是已保存，不当成没有添加", async () => {
  const { recipient, gateway, funds, handlers, inputs, confirmed, lose } = start();
  await confirmed();
  lose(false);
  await expect(recipient.add(wanted, secrets, account)).rejects.toBe(lost);
  gateway.call.mockRejectedValueOnce(refuse("RATE_LIMITED"));
  await expect(recipient.add(wanted, secrets, account)).rejects.toThrow("RATE_LIMITED");
  expect(recipient.read()).toMatchObject({ wanted, stuck: false });
  gateway.call.mockImplementationOnce(async () => {
    // The first request arrives late, and then this one is refused.
    handlers.addBeneficiary(inputs()[0] as Input<"addBeneficiary">);
    throw refuse("OTP_INVALID");
  });
  expect(await recipient.add(wanted, secrets, account)).toBe("found");
  expect(funds.saved).toHaveLength(1);
  // Never sent without an answer before: the refusal stands, and nothing is looked up.
  gateway.call.mockClear();
  await confirmed(other);
  await expect(recipient.add(other, { ...secrets, otp: "000000" }, account)).rejects.toThrow(
    "OTP_INVALID",
  );
  expect(gateway.call.mock.calls.some(([name]) => name === "lookupBeneficiary")).toBe(false);
});
