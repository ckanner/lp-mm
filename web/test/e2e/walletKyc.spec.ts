import { readFileSync } from "node:fs";
import { AxeBuilder } from "@axe-core/playwright";
import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";
import type { KycForm } from "../../packages/contracts/src/kyc";
import { type Locale, type MessageKey, translate } from "../../packages/contracts/src/wallet";
import { buttonTab } from "./buttonTab";
import { press } from "./press";
import { origin, Refusal, WalletServer } from "./walletServer";

// Synthetic people and companies of the shared samples. Never a real document.
const { forms } = JSON.parse(readFileSync("../contracts/examples/kyc.json", "utf8")) as {
  forms: Record<"elsewhere" | "china" | "company", KycForm>;
};
const picture = { name: "synthetic.png", mimeType: "image/png", buffer: Buffer.alloc(2048, 1) };

function reader(page: Page, locale: Locale, width: number) {
  const t = (key: string, params = {}) => translate(locale, key as MessageKey, params);
  const main = page.getByRole("main");
  const button = (name: string) => main.getByRole("button", { name, exact: true });
  const on = {
    t,
    button,
    press: (key: string) => press(button(t(key))),
    see: (key: string, params = {}) =>
      expect(main.getByText(t(key, params), { exact: true }).first()).toBeVisible(),
    field: (section: string, id: string, within: Page | Locator = page) =>
      within.getByLabel(t(`kyc.field.${section}.${id}`), { exact: true }),
    choose: (type: "INDIVIDUAL" | "BUSINESS") =>
      main.getByRole("radio", { name: t(`applicantType.${type}`), exact: true }).check(),
    /** Answers whatever the page asks for, in its own order. */
    async fill(section: string, values: Readonly<Record<string, string>>, within?: Locator) {
      // First those that decide what else is asked.
      const lists = ["nationality", "residenceCountry", "registrationCountry", "operatingCountry"];
      const order = Object.entries(values).sort(
        ([a], [b]) => Number(lists.includes(b)) - Number(lists.includes(a)),
      );
      for (const [id, value] of order) {
        const control = on.field(section, id, within);
        const tag = await control.evaluate(
          (node) => `${node.tagName} ${node.getAttribute("type")}`,
        );
        if (tag.startsWith("SELECT")) await control.selectOption(value);
        else if (tag.startsWith("DIV"))
          await control.getByRole("radio", { name: t(`kyc.option.boolean.${value}`) }).check();
        else if (tag.endsWith("checkbox")) await control.check();
        else await control.fill(value);
      }
    },
    async attach(slot: string, file = picture, within: Page | Locator = main) {
      const named = (key: string) =>
        within.getByRole("button", { name: `${t(key)} ${t(`kyc.slot.${slot}`)}`, exact: true });
      const opened = page.waitForEvent("filechooser");
      await named("kyc.paper.choose").or(named("kyc.paper.replace")).click();
      await (await opened).setFiles(file);
    },
    /** Fits the screen, is readable by assistive technology, and is on record. */
    async inspect(name: string) {
      const wide = () => document.documentElement.scrollWidth <= innerWidth;
      expect(await page.evaluate(wide)).toBe(true);
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => v.id)).toEqual([]);
      // A choice is pressed by its label. Firefox lays out in 1/60 px.
      const targets =
        "main button, main a, main select, main textarea, main .kyc-choice, main .wallet-field > input";
      for (const height of await page
        .locator(targets)
        .evaluateAll((all) => all.map((node) => node.getBoundingClientRect().height)))
        expect(height).toBeGreaterThanOrEqual(44 - 1 / 60);
      await page.screenshot({
        path: `artifacts/browser/wallet-kyc-${name}-${locale}-${width}.png`,
        fullPage: true,
      });
    },
  };
  return on;
}
async function start(context: BrowserContext, status = "UNSUBMITTED") {
  const server = new WalletServer();
  server.kyc.status = status;
  await server.attach(context);
  server.signIn();
  return server;
}
async function open(page: Page, locale: Locale = "zh-CN", width = 1440) {
  await page.addInitScript((value) => localStorage.setItem("lpmm:locale:wallet", value), locale);
  await page.setViewportSize({ width, height: 812 });
  await page.goto(`${origin}/app#/onboarding`);
  return reader(page, locale, width);
}
/** What a script, an extension or the next user of this browser could read. */
const readable = (page: Page) =>
  page.evaluate(() =>
    [
      document.documentElement.outerHTML,
      window.location.href,
      JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
    ].join(" "),
  );
function saved(name: keyof typeof forms, server: WalletServer) {
  const { applicantType, fields, owners = [], documents } = forms[name];
  const { declaration: _, ...rest } = fields;
  server.kyc.draft = {
    applicationId: "A1",
    revision: "3",
    applicantType,
    schemaVersion: 3,
    fields: rest,
    owners: owners.map(({ ownerId, fields }) => ({ ownerId, fields: { ...fields } })),
    attachments: documents.map(({ slot, ownerId = "" }, i) => ({
      attachmentId: `00000000-0000-4000-8000-00000000000${i}`,
      slot,
      ownerId,
      mediaType: "image/png",
      size: 2048,
      sha256: "a".repeat(64),
      scanStatus: "CLEAN",
      uploadedAt: "2026-12-24T01:00:00.000Z",
    })),
    savedAt: "2026-12-24T01:00:00.000Z",
  };
}

for (const width of [375, 1440])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`开户 · ${width} px · ${locale} · 个人资料填写、附件、提交与审核进度`, async ({
      context,
      page,
    }) => {
      test.setTimeout(90000);
      const server = await start(context);
      server.kyc.scan = "QUARANTINED";
      const on = await open(page, locale, width);
      await on.see("kyc.sandbox");
      await on.inspect("start");
      await on.choose("INDIVIDUAL");
      await expect(on.field("individual", "declaration")).not.toBeChecked();
      await expect(on.field("individual", "chinaIdNumber")).toHaveCount(0);
      await on.press("kyc.submit");
      await expect(page.locator(".kyc-flaws")).toBeFocused();
      await on.inspect("invalid");
      await page.locator(".kyc-flaws").getByRole("button").first().press("Enter");
      await expect(on.field("individual", "firstName")).toBeFocused();

      const { fields, documents } = forms.china;
      await on.fill("individual", fields);
      for (const { slot } of documents) {
        await on.attach(slot);
        await expect(
          on.button(`${on.t("kyc.paper.replace")} ${on.t(`kyc.slot.${slot}`)}`),
        ).toBeVisible();
      }
      expect(server.stored.map((row) => row.slot)).toEqual(documents.map((row) => row.slot));
      await on.press("kyc.submit");
      await on.see("kyc.scanning");
      expect(server.kyc.submissions).toHaveLength(0);
      await on.inspect("scanning");
      const { draft } = server.kyc;
      if (!draft) throw new Error("no draft");
      const attachments = draft.attachments.map((row) => ({ ...row, scanStatus: "CLEAN" }));
      server.kyc.draft = { ...draft, attachments };
      for (const text of ["11010519491231002X", "X00000001"])
        expect(await readable(page)).not.toContain(text);
      await on.press("kyc.submit");
      await on.see("kyc.locked");
      expect(server.kyc.draft.fields).toEqual(fields);
      expect(server.kyc.submissions).toHaveLength(1);

      server.decide("APPROVED_KYC_VENDOR", [
        ["INTERNAL", "APPROVED"],
        ["KYC_VENDOR", "APPROVED"],
        ["VA_PROVIDER", "WAITING"],
      ]);
      await on.press("kyc.refresh");
      await on.see("kyc.next.APPROVED_KYC_VENDOR");
      await on.inspect("vendor-approved");
      // Assets and conversion stay locked, and lead back here.
      await page.goto(`${origin}/app#/convert`);
      await expect(page).toHaveURL(/#\/onboarding$/);
      expect(server.outside).toEqual([]);
    });

    test(`开户 · ${width} px · ${locale} · 企业负责人增删，被拒后保留资料修改重提`, async ({
      context,
      page,
    }) => {
      test.setTimeout(90000);
      const server = await start(context);
      const on = await open(page, locale, width);
      await on.choose("BUSINESS");
      const { fields, documents, owners = [] } = forms.company;
      await on.fill("business", fields);
      const person = (n: number) =>
        page.getByRole("group", { name: on.t("kyc.owner", { n: String(n) }), exact: true });
      await on.press("kyc.owners.add");
      await expect(on.field("owner", "name", person(2))).toBeFocused();
      await on.press("kyc.owners.add");
      await expect(person(3)).toBeVisible();
      for (const key of ["remove", "confirm"])
        await on.button(`${on.t(`kyc.owner.${key}`)} ${on.t("kyc.owner", { n: "3" })}`).click();
      await expect(person(3)).toHaveCount(0);
      await expect(page.getByRole("heading", { name: on.t("kyc.owners") })).toBeFocused();
      for (const [i, owner] of owners.entries()) {
        await on.fill("owner", owner.fields, person(i + 1));
        await on.attach("ownerId", picture, person(i + 1));
      }
      for (const { slot, ownerId } of documents) if (!ownerId) await on.attach(slot);
      await expect.poll(() => server.stored.length).toBe(documents.length);
      await on.inspect("business");
      await on.press("kyc.submit");
      await on.see("kyc.locked");

      // Refused for good, until somebody releases it.
      const refuse = (again: boolean) =>
        server.decide(
          "REJECTED_INTERNAL",
          [["INTERNAL", "REJECTED"]],
          "Synthetic reason: the chart is out of date.",
          again,
        );
      refuse(false);
      await on.press("kyc.refresh");
      await expect(page.getByText(/^Synthetic reason/)).toBeVisible();
      await expect(page.locator("form")).toHaveCount(0);
      await on.inspect("refused");
      refuse(true);
      await on.press("kyc.refresh");
      await on.see("kyc.again");
      await expect(on.field("business", "companyName")).toHaveValue("Sample Inc");
      await expect(on.field("business", "declaration")).not.toBeChecked();
      await on.inspect("rejected");
      await on.attach("ownershipChart");
      await expect.poll(() => server.stored.length).toBe(documents.length + 1);
      await on.field("business", "companyName").fill("Sample Two Inc");
      await on.field("business", "declaration").check();
      await on.press("kyc.resubmit");
      await on.see("kyc.locked");
      expect(server.kyc.submissions).toHaveLength(2);
      expect(server.kyc.draft?.fields.companyName).toBe("Sample Two Inc");
      expect(server.outside).toEqual([]);
    });
  }

test("开户 · 两个标签页各改一处，后保存的一方看到差异再选择，退出时两页同时清空", async ({
  context,
  page,
}) => {
  const server = await start(context);
  saved("elsewhere", server);
  const on = await open(page, "zh-CN", 375);
  const other = await context.newPage();
  const there = await open(other, "zh-CN", 375);
  await on.field("individual", "city").fill("本页城市");
  await there.field("individual", "city").fill("另一页城市");
  await there.press("kyc.save");
  await expect(other.getByText(/^已保存于/)).toBeVisible();
  await on.press("kyc.save");
  await on.see("kyc.conflict");
  await expect(page.getByRole("row", { name: "城市 本页城市 另一页城市" })).toBeVisible();
  expect(server.kyc.draft?.fields.city).toBe("另一页城市");
  await on.inspect("conflict");
  await on.press("kyc.conflict.keep");
  await on.press("kyc.save");
  await expect(page.getByText(/^已保存于/)).toBeVisible();
  expect(server.kyc.draft?.fields.city).toBe("本页城市");

  await there.field("individual", "city").fill("没有保存");
  await page.getByRole("button", { name: on.t("action.signOut") }).click();
  for (const tab of [page, other]) {
    await expect(tab.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
    expect(await readable(tab)).not.toMatch(/城市|没有保存/);
  }
});

test("开户 · 填写要求换版后不替客户声明，提交等待答复时不能修改", async ({ context, page }) => {
  const server = await start(context);
  saved("elsewhere", server);
  Object.assign(server.kyc.draft?.fields ?? {}, { declaration: "true" });
  server.kyc.savedFor -= 1;
  const on = await open(page, "zh-CN", 375);
  const declaration = on.field("individual", "declaration");
  await expect(declaration).not.toBeChecked();
  await declaration.check();
  await on.press("kyc.submit");
  await on.see("kyc.renewed");
  await expect(declaration).not.toBeChecked();
  expect(server.kyc.submissions).toHaveLength(0);
  expect(server.kyc.draft?.fields).not.toHaveProperty("declaration");
  await on.inspect("renewed");

  await declaration.check();
  let answer = () => {};
  const held = new Promise<void>((done) => {
    answer = done;
  });
  await page.route("**/wallet/v1/kyc/submissions", async (route) => {
    await held;
    await route.fallback();
  });
  await on.press("kyc.submit");
  await expect(on.field("individual", "city")).toBeDisabled();
  await expect(declaration).toBeDisabled();
  await expect(on.field("individual", "city")).toHaveValue("Sample City");
  await on.inspect("submitting");
  answer();
  await on.see("kyc.locked");
  expect(server.kyc.submissions).toHaveLength(1);
  expect(server.kyc.draft?.fields).toHaveProperty("declaration", "true");
});

test("开户 · 保存与提交断线后按原请求核对，离线时不发送", async ({ context, page }) => {
  const server = await start(context);
  saved("elsewhere", server);
  const on = await open(page);
  await on.field("individual", "city").fill("Changed");
  server.next.set("saveKycDraft", () => "drop");
  await on.press("kyc.save");
  await on.see("kyc.unknown");
  await context.setOffline(true);
  await on.press("kyc.save");
  await on.see("form.offline");
  expect(server.sent("saveKycDraft")).toBe(1);
  await context.setOffline(false);
  await on.press("kyc.save");
  await expect(page.getByText(/^已保存于/)).toBeVisible();
  expect(server.sent("saveKycDraft")).toBe(2);
  await on.field("individual", "declaration").check();
  server.next.set("submitKyc", () => "drop");
  await on.press("kyc.submit");
  await on.see("kyc.unknown");
  expect(server.kyc.submissions).toHaveLength(0);
  await on.press("kyc.submit");
  await on.see("kyc.locked");
  expect(server.kyc.submissions).toHaveLength(1);
});

test("开户 · 附件上传缓慢、未配置存储、断线重传、类型不符与未通过检查", async ({
  context,
  page,
}) => {
  const server = await start(context);
  saved("elsewhere", server);
  const on = await open(page, "zh-CN", 375);
  const slot = on.t("kyc.slot.passport");
  let release: () => void = () => undefined;
  server.storing = () => new Promise((done) => (release = done));
  await on.attach("passport");
  await on.see("kyc.paper.sending");
  // Says why, although it does nothing else meanwhile.
  await on.button(on.t("kyc.submit")).press("Enter");
  await on.see("kyc.uploading");
  await on.inspect("sending");
  release();
  await expect.poll(() => server.stored.length).toBe(1);
  await expect(page.getByText(on.t("kyc.uploading"))).toHaveCount(0);

  server.storing = () => {
    throw new Refusal("UPLOADS_CLOSED");
  };
  await on.attach("passport");
  await expect(page.getByText(/^目前不能上传附件/)).toBeVisible();
  const again = on.button(`${on.t("kyc.paper.retry")} ${slot}`);
  await expect(again).toHaveCount(0);
  await expect(on.field("individual", "city")).toHaveValue("Sample City");
  await on.inspect("storage-closed");
  // Too many at once: this one can be sent again when the wait is over.
  server.storing = () => {
    throw new Refusal("UNAVAILABLE", 2);
  };
  await on.attach("passport");
  await on.see("kyc.paper.busy");
  await expect(again).toHaveAttribute("aria-disabled", "true");
  await expect(again).toHaveAttribute("aria-disabled", "false");
  await again.click();
  await expect.poll(() => server.stored.length).toBe(2);

  await context.setOffline(true);
  await on.attach("passport");
  await on.see("form.offline");
  await context.setOffline(false);
  await on.button(`${on.t("kyc.paper.retry")} ${slot}`).click();
  await expect.poll(() => server.stored.length).toBe(3);

  const before = server.requests.length;
  await on.attach("passport", { ...picture, name: "synthetic.gif", mimeType: "image/gif" });
  await on.see("problem.ATTACHMENT_INVALID");
  await on.attach("passport", { ...picture, buffer: Buffer.alloc(5242881) });
  await on.see("problem.ATTACHMENT_TOO_LARGE");
  expect(server.requests).toHaveLength(before);
  await on.button(`${on.t("kyc.paper.discard")} ${slot}`).click();
  server.kyc.scan = "REJECTED";
  await on.attach("passport");
  await on.see("kyc.paper.harmful");
  await on.inspect("harmful");
});

test("开户 · 只用键盘填写、保存，有未保存内容时离开先提醒", async ({
  context,
  page,
  browserName,
}) => {
  const server = await start(context);
  saved("elsewhere", server);
  const on = await open(page);
  const tab = buttonTab(browserName);
  await on.field("individual", "firstName").focus();
  await page.keyboard.press(tab);
  await expect(on.field("individual", "middleName")).toBeFocused();
  await page.keyboard.type("Q");
  const radio = (value: string) =>
    on
      .field("individual", "politicallyExposed")
      .getByRole("radio", { name: on.t(`kyc.option.boolean.${value}`) });
  await radio("false").focus();
  await page.keyboard.press("ArrowUp");
  await expect(radio("true")).toBeChecked();
  await expect(radio("true")).toBeFocused();
  await on.see("kyc.unsaved");

  // Going to another page keeps it, and says so.
  await page.getByRole("link", { name: on.t("page.account"), exact: true }).press("Enter");
  await on.see("notice.kycUnsaved", { page: on.t("page.onboarding") });
  await page.goBack();
  await expect(on.field("individual", "middleName")).toHaveValue("Q");
  const asked: string[] = [];
  page.on("dialog", async (dialog) => {
    asked.push(dialog.type());
    await dialog.dismiss();
  });
  await page.close({ runBeforeUnload: true });
  await expect.poll(() => asked).toEqual(["beforeunload"]);
  await on.button(on.t("kyc.save")).press("Enter");
  await expect(page.getByText(/^已保存于/)).toBeVisible();
  expect(server.kyc.draft?.fields).toMatchObject({ middleName: "Q", politicallyExposed: "true" });
  await page.reload();
  await expect(on.field("individual", "middleName")).toHaveValue("Q");
  expect(asked).toHaveLength(1);
});
