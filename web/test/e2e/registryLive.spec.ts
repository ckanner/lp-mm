import { expect, test } from "@playwright/test";
import sample from "../fixtures/registry.json" with { type: "json" };
import { depositLedger, wide } from "../opsBusiness";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

// Even synthetic bank numbers should stay out of traces and screenshots.
test.use({ trace: "off", screenshot: "off", video: "off" });
for (const width of widths) {
  test(`BG03 · ${width} px · 字典改名、外部账户一次查号、账本预览和只读隔离`, async ({ page }) => {
    const grants = [
      ...wide,
      "REGISTRY_READ",
      "DICTIONARY_MANAGE",
      "EXTERNAL_MANAGE",
      "ACCOUNT_MANAGE",
      "BANK_REVEAL",
    ];
    const internal = `${"8".repeat(8)}5001`;
    const writes: string[] = [],
      selected: string[] = [];
    const preview = {
      role: "FEE",
      owner: "issuer",
      subaccount: "maker",
      currency: "USD",
      name: "FEE / issuer / maker / USD",
      category: "FEE",
      balance: "0",
      status: "",
      version: "",
      updatedAt: "",
      ledgerKey: "A-maker",
    };
    const proof = "copy-1",
      reason = "核对登记资料";
    const { button, checkpoint, profile, errors } = await openConsole(
      page,
      width,
      grants,
      (req, url) => {
        const target = url.pathname;
        if (req.method() === "GET") {
          if (target === "/ops/v1/dictionaries" && url.search === "?status=ACTIVE&limit=100")
            return { json: sample.dictionaries };
          if (
            target === "/ops/v1/dictionaries" &&
            url.search === (writes.length ? "?id=JPY&kind=CURRENCY&limit=50" : "?limit=50")
          ) {
            const items = sample.dictionaries.items.map((row) =>
              row.code === "JPY" && writes.length ? { ...row, version: "2", name: "日元" } : row,
            );
            return {
              json: {
                ...sample.dictionaries,
                items: writes.length ? items.filter((x) => x.code === "JPY") : items,
              },
            };
          }
          if (
            target === "/ops/v1/externals" &&
            url.search === (writes.includes("externals") ? "?id=b&limit=10" : "?limit=10")
          )
            return {
              json: {
                ...sample.externals,
                items: writes.includes("externals")
                  ? sample.externals.items.filter((row) => row.id === "b")
                  : sample.externals.items,
              },
            };
          if (
            target === "/ops/v1/accounts" &&
            url.search ===
              (writes.includes("accounts") ? "?id=A-maker&currency=USD&limit=50" : "?limit=50")
          ) {
            const items = writes.includes("accounts")
              ? [
                  {
                    ...preview,
                    version: "1",
                    status: "ACTIVE",
                    updatedAt: sample.accounts.items[0]?.updatedAt,
                  },
                ]
              : [depositLedger, ...sample.accounts.items];
            return { json: { ...sample.accounts, items } };
          }
          if (
            target === "/ops/v1/accounts/preview" &&
            url.search === "?role=FEE&owner=issuer&subaccount=maker&currency=USD"
          )
            return { json: preview };
        }
        if (req.method() !== "POST" || url.search) return undefined;
        const body = req.postDataJSON(),
          operationId = body.operationId;
        if (!operationId || body.proof !== proof || body.reason !== reason)
          throw Error("操作意图不匹配");
        selected.push(operationId);
        const receipt = (section: string, kind: string, resourceId: string, version: string) => {
          writes.push(section);
          return {
            operationId,
            status: "APPLIED",
            revision: "8",
            audit: {
              actor: "finance",
              version,
              operationId,
              section,
              kind,
              resourceId,
              oldValue: "",
              newValue: "核实",
              currency: "",
              effectiveAt: new Date().toISOString(),
              reason,
            },
          };
        };
        if (
          target === "/ops/v1/dictionaries" &&
          body.action === "RENAME" &&
          body.name === "日元" &&
          body.expectedVersion === "1" &&
          body.kind === "CURRENCY" &&
          body.code === "JPY"
        )
          return { json: receipt("dictionaries", "DICTIONARY_MANAGE", "CURRENCY:JPY", "2") };
        if (
          target === "/ops/v1/bank-reveals" &&
          body.action === "REVEAL" &&
          body.id === "b" &&
          body.target === "EXTERNAL" &&
          body.expectedVersion === "1"
        )
          return {
            json: {
              receipt: receipt("externals", "BANK_REVEAL", "b", "1"),
              disclosure: {
                revealId: operationId,
                number: internal,
                expiresAt: new Date(Date.now() + 60000).toISOString(),
              },
            },
          };
        if (
          target === "/ops/v1/accounts" &&
          body.action === "CREATE" &&
          body.currency === "USD" &&
          body.expectedVersion === "0" &&
          body.subaccount === "maker" &&
          body.owner === "issuer" &&
          body.role === "FEE" &&
          !body.name
        )
          return { json: receipt("accounts", "ACCOUNT_MANAGE", "A-maker:USD", "1") };
        return undefined;
      },
    );
    const approve = async (title: string) => {
      const before = writes.length;
      await page.getByLabel("核验依据编号").fill(proof);
      await page.getByLabel("操作原因").fill(reason);
      await button(`复核${title}`).press("Enter");
      await expect(button("返回修改")).toBeFocused();
      expect(writes).toHaveLength(before);
      const current = await page.getByText(/^[a-f0-9-]{36}$/).textContent();
      await button(`确认${title}`).press("Enter");
      await expect.poll(() => selected[before]).toBe(current);
    };
    const reviewDisable = async (title: string) => {
      const before = writes.length;
      await page.getByLabel("核验依据编号").fill(proof);
      await page.getByLabel("操作原因").fill(reason);
      await button(`复核${title}`).press("Enter");
      await expect(button("返回修改")).toBeFocused();
      await expect(
        page.getByText(
          "本法人当前交易配置将失效。重新核准前暂停新报价和新对冲，在途订单仍须核查。",
        ),
      ).toBeVisible();
      if (title === "停用账本账户")
        await expect(
          page.getByText("余额为零仍须核对开户记录、交易配置和未清义务。仍在使用的账户不能停用。"),
        ).toBeVisible();
      await checkpoint(`BG03-${title}`);
      await button("返回修改").press("Enter");
      expect(writes).toHaveLength(before);
    };
    await page.getByLabel("变更方式").selectOption("DISABLE");
    await reviewDisable("停用字典项");
    await page.getByLabel("变更方式").selectOption("RENAME");
    await page.getByLabel("新显示名").fill("日元");
    await approve("修改显示名");
    await expect(page.getByRole("heading", { name: "日元", exact: true })).toBeVisible();
    await button("外部账户").press("Enter");
    await expect(page.getByText("•••• 5001")).toBeVisible();
    await checkpoint("BG03-bound");
    await page.getByLabel("账户操作").selectOption("DISABLE");
    await reviewDisable("停用外部账户");
    await page.getByLabel("账户操作").selectOption("REVEAL");
    await approve("查看完整银行账号");
    await expect(button("隐藏并返回")).toBeVisible();
    expect(
      await page
        .locator(".bank-disclosure strong")
        .evaluate((el, n) => el.textContent === n, internal),
    ).toBe(true);
    expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
    await button("隐藏并返回").press("Enter");
    await expect(page.getByText("•••• 5001")).toBeVisible();
    expect(
      await page.locator("body").evaluate((el, n) => (el.textContent ?? "").includes(n), internal),
    ).toBe(false);
    await button("账本账户").press("Enter");
    await expect(page.getByText(/预存户按开户获准币种建立，本页只供查看/)).toBeVisible();
    await expect(page.getByRole("heading", { name: depositLedger.name })).toBeVisible();
    await expect(page.getByText("客户预存户 · client", { exact: true })).toBeVisible();
    await expect(page.getByText(depositLedger.ledgerKey, { exact: true })).toBeVisible();
    await expect(button(/停用账本账户/)).toHaveCount(0);
    await checkpoint("BG03-client-deposit");
    await button("新增账本账户").press("Enter");
    await expect(page.getByLabel("账户类别").locator('option[value="MARGIN"]')).toHaveCount(0);
    await page.getByLabel("账户类别").selectOption("FEE");
    await page.getByLabel("子账户").fill("maker");
    await page.getByLabel("币种").selectOption("USD");
    await button("预览账户名").press("Enter");
    await expect(page.getByText(preview.name, { exact: true })).toBeVisible();
    await checkpoint("BG03-preview");
    await approve("新增账本账户");
    await expect(page.getByRole("heading", { name: preview.name, exact: true })).toBeVisible();
    await reviewDisable("停用账本账户");
    expect(writes).toEqual(["dictionaries", "externals", "accounts"]);
    writes.length = 0;
    profile.grants = ["OPS_CONTEXT", "REGISTRY_READ"];
    profile.role = "ops-reader";
    profile.principal = "viewer";
    await page.reload();
    await button("外部账户").press("Enter");
    await expect(page.getByText("•••• 5001")).toBeVisible();
    await expect(button(/新增|复核/)).toHaveCount(0);
    await button("账本账户").press("Enter");
    await expect(page.getByRole("region", { name: "账本账户", exact: true })).toBeVisible();
    await expect(page.getByText(/导入开户请按原始开户凭据核查/)).toBeVisible();
    await expect(button(/新增|复核|查配置变更/)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

for (const width of widths) {
  test(`BG03 · ${width} px · 银行别名重合时按编号检索并核对正确的账本`, async ({ page }) => {
    const original = sample.externals.items.find((row) => row.kind === "BANK");
    const ledger = sample.accounts.items.find(
      (row) => row.role === "BANK" && row.currency === "USD",
    );
    if (!original || !ledger) throw new Error("缺少银行样例");
    const ids = ["ref-2026_1212", "ref-2026_1213"];
    const accounts = ids.map((externalId, index) => ({
      ...ledger,
      externalId,
      ledgerKey: `A-${String(index + 1).repeat(40)}`,
      subaccount: "BANK-HIDDEN",
      name: "BANK / wire / BANK-HIDDEN / USD",
    }));
    const items = accounts.map((row) => ({
      ...original,
      id: row.externalId,
      accountAlias: "BANK-HIDDEN",
      name: "已隐藏",
      bank: { ...original.bank, holder: "已隐藏" },
      accounts: [row],
    }));
    const selected = items[1];
    if (!selected) throw new Error("缺少第二笔样例");
    const calls: string[] = [];
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      [...wide, "REGISTRY_READ"],
      (req, url) => {
        if (req.method() !== "GET") return;
        if (url.pathname === "/ops/v1/dictionaries" && url.search === "?limit=50")
          return { json: sample.dictionaries };
        if (url.pathname === "/ops/v1/accounts" && url.search === "?limit=50")
          return { json: { ...sample.accounts, items: accounts } };
        if (url.pathname !== "/ops/v1/externals") return;
        calls.push(url.search);
        if (url.search === "?limit=10") return { json: { ...sample.externals, items } };
        if (url.search === `?id=${selected.id}&limit=10`)
          return { json: { ...sample.externals, items: [selected] } };
        return undefined;
      },
    );
    await button("外部账户").press("Enter");
    await expect(page.getByText(`已隐藏 · ${selected.id}`)).toBeVisible();
    await page.getByLabel("编号或名称").fill(selected.id);
    await expect(button("查询目录")).toBeDisabled();
    await page.getByRole("combobox", { name: "查找方式" }).selectOption("id");
    await expect(page.getByLabel("外部账户编号")).toHaveValue("");
    await page.getByLabel("外部账户编号").fill(selected.id);
    await button("查询目录").press("Enter");
    await expect(page.getByText("•••• 5001")).toBeVisible();
    await expect(page.getByText("已隐藏 · ref-2026_1212")).toHaveCount(0);
    await expect(
      page.getByText(selected.accounts[0]?.ledgerKey ?? "missing", { exact: true }),
    ).toBeVisible();
    await expect(button(/查看完整|停用/)).toHaveCount(0);
    expect(calls).toEqual(["?limit=10", `?id=${selected.id}&limit=10`]);
    await checkpoint("BG03-bank-id");
    await button("账本账户").press("Enter");
    await expect(button(/外部账户 ref-2026_1212 · 账本键 A-1/)).toBeVisible();
    await button(/外部账户 ref-2026_1213 · 账本键 A-2/).press("Enter");
    const pane = page.getByRole("region", { name: "账本账户详情" });
    await expect(pane.getByText(selected.id, { exact: true })).toBeVisible();
    await expect(pane.getByText(`A-${"2".repeat(40)}`, { exact: true })).toBeVisible();
    await expect(pane.getByText("ref-2026_1212", { exact: true })).toHaveCount(0);
    await checkpoint("BG03-bank-ledger");
    expect(errors).toEqual([]);
  });
}
