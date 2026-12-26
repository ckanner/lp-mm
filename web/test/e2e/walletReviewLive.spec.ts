import { deflateSync } from "node:zlib";
import { expect, type Page, test } from "@playwright/test";
import sample from "../fixtures/wallet-review.json" with { type: "json" };
import { buttonTab } from "./buttonTab";
import { openConsole } from "./consoleJourney";

const me = "finance",
  first = sample.application.applicationId,
  lost = sample.recovery.recoveryId,
  customers = "/ops/v1/wallet/customers",
  item = `/ops/v1/wallet/applications/${first}`,
  recovery = `/ops/v1/wallet/recoveries/${lost}`,
  fields = "/ops/v1/wallet/field-views",
  pages = "/ops/v1/wallet/attachment-views";
const secret = "SYNTHETIC-ORIGINAL";

/** A page of a document, drawn as large as the server draws it. */
function png(width: number, height: number) {
  const part = (kind: string, data: Buffer) => {
    const body = Buffer.concat([Buffer.from(kind), data]);
    let sum = 0xffffffff;
    for (const byte of body) {
      sum ^= byte;
      for (let bit = 0; bit < 8; bit++) sum = (sum >>> 1) ^ (sum & 1 ? 0xedb88320 : 0);
    }
    const frame = Buffer.alloc(body.length + 8);
    frame.writeUInt32BE(data.length);
    body.copy(frame, 4);
    frame.writeUInt32BE((sum ^ 0xffffffff) >>> 0, body.length + 4);
    return frame;
  };
  const head = Buffer.alloc(13);
  head.writeUInt32BE(width);
  head.writeUInt32BE(height, 4);
  head[8] = 8;
  const lines = Buffer.alloc((width + 1) * height, 0xd0);
  for (let row = 0; row < height; row++) lines[row * (width + 1)] = 0;
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    part("IHDR", head),
    part("IDAT", deflateSync(lines)),
    part("IEND", Buffer.alloc(0)),
  ]);
}
const sheet = (count: string) => ({
  body: png(1131, 1600),
  headers: {
    "Content-Type": "image/png",
    "Cache-Control": "no-store",
    "X-Page-Count": count,
    "X-Page-Plain": "false",
    "X-Page-Expires": "2026-12-20T08:02:01.000Z",
  },
});
const receipt = (operationId: string, audit: object, status = "APPLIED") => ({
  ...sample.decided,
  operationId,
  status,
  audit: { ...sample.decided.audit, operationId, actor: me, ...audit },
});
/** Nothing that was opened may be anywhere but on the page. */
async function kept(page: Page) {
  const rest = await page.evaluate(async () => [
    location.href,
    document.title,
    JSON.stringify(history.state),
    JSON.stringify({ ...localStorage }),
    JSON.stringify({ ...sessionStorage }),
    document.cookie,
    String((await caches.keys()).length),
  ]);
  return rest.join("\n");
}
async function hide(page: Page) {
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, value: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
}
/** The gate checks the session again before it shows the page. */
async function comeBack(page: Page) {
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
}

for (const width of [360, 375, 390, 768, 1280]) {
  test(`OC07 · ${width} px · 名单、原文、附件与初审，结果不明时用原号重试`, async ({
    page,
    browserName,
  }) => {
    const writes: Record<string, string>[] = [],
      looks: Record<string, string>[] = [];
    let seen = false,
      state = "PENDING_INTERNAL";
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      ["WALLET_COMPLIANCE"],
      (req, url) => {
        const path = url.pathname,
          body = req.method() === "POST" ? req.postDataJSON() : undefined;
        if (path === customers && !body) return { json: sample.customers };
        if (path === item && !body)
          return {
            json: {
              ...sample.application,
              status: state,
              actions:
                state !== "PENDING_INTERNAL" ? [] : seen ? ["APPROVE", "REJECT"] : ["REJECT"],
              unseen: seen ? [] : sample.application.papers.map((row) => row.attachmentId),
            },
          };
        if (path === fields && body) {
          looks.push(body);
          return {
            json: {
              receipt: receipt(body.operationId, {
                kind: "WALLET_VIEW_FIELDS",
                newValue: body.section,
              }),
              disclosure: {
                section: body.section,
                ownerId: "",
                fields: [{ field: "passportNumber", value: secret }],
                expiresAt: "2026-12-20T08:02:01.000Z",
              },
            },
          };
        }
        if (path === pages && body) {
          looks.push(body);
          if (body.page === "2") seen = true;
          return sheet("2");
        }
        if (path === `${item}/decisions` && body) {
          writes.push(body);
          state = "APPROVED_INTERNAL";
          // It took effect, and nobody hears of it.
          if (writes.length === 1)
            return { status: 500, json: { code: "INTERNAL", requestId: "R" } };
          return {
            json: receipt(body.operationId, {
              kind: "WALLET_KYC_APPROVE",
              newValue: "APPROVED_INTERNAL",
            }),
          };
        }
        // Asked at once, the server does not know the number yet.
        if (path.startsWith("/ops/v1/operations/") && !body)
          return { status: 404, json: { code: "NOT_FOUND", requestId: "R" } };
        return undefined;
      },
    );
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("钱包客户");
    await expect(page.getByText("J*** R***")).toBeVisible();
    await expect(page.getByText("已保存草稿，未提交")).toBeVisible();
    await expect(page.getByRole("button", { name: /^打开申请/ })).toHaveCount(2);
    await checkpoint("OC07-customers");
    await button(`打开申请 ${first}`).press("Enter");
    await expect(page.getByRole("heading", { name: `申请 ${first}` })).toBeFocused();
    await expect(button("查看原文，证件号码")).toBeDisabled();
    await expect(button("通过初审")).toHaveCount(0);
    await page.getByLabel("查看的依据编号").fill("CASE-8");
    await button("查看原文，证件号码").press("Enter");
    await expect(page.getByText(secret)).toBeVisible();
    await button("打开第 1 页，护照资料页").press("Enter");
    const picture = page.getByRole("img", { name: "护照资料页，第 1 页，共 2 页" });
    await expect(picture).toBeVisible();
    expect(
      await picture.evaluate((img: HTMLImageElement) => [img.naturalWidth, img.src.slice(0, 22)]),
    ).toEqual([1131, "data:image/png;base64,"]);
    await checkpoint("OC07-case");
    // The page scrolls in its own box, and the keyboard reaches it in either size.
    const box = page.getByRole("region", { name: "护照资料页第 1 页图像" });
    await box.focus();
    await expect(box).toBeFocused();
    await button("放大，护照资料页").press("Enter");
    await box.focus();
    await page.keyboard.press("ArrowDown");
    await expect.poll(() => box.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    await button("下一页，护照资料页").press("Enter");
    await expect(page.getByRole("img", { name: "护照资料页，第 2 页，共 2 页" })).toBeVisible();
    await expect(page.getByText("您已看完每一页")).toBeVisible();
    for (const text of [secret, "data:image", "CASE-8"])
      expect(await kept(page)).not.toContain(text);
    expect((await kept(page)).endsWith("\n0")).toBe(true);
    await hide(page);
    await expect(page.locator(".wallet-page img")).toHaveCount(0);
    await comeBack(page);
    await expect(page.getByText(secret)).toHaveCount(0);
    await expect(page.locator(".wallet-page img")).toHaveCount(0);
    await expect(page.getByText(/内容已清除/)).toHaveCount(2);
    expect(looks).toHaveLength(3);

    await button("通过初审").press("Enter");
    const next = button("下一步：核对通过初审");
    for (const check of await page.getByRole("checkbox").all()) {
      await expect(next).toBeDisabled();
      await check.press("Space");
    }
    await page.getByLabel("内部备注（选填）").focus();
    await page.keyboard.press(buttonTab(browserName));
    await expect(next).toBeFocused();
    await checkpoint("OC07-checklist");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "请核对：通过初审" })).toBeFocused();
    expect(writes).toEqual([]);
    await button("确认通过初审").press("Enter");
    await expect(page.getByRole("heading", { name: "操作结果待核实" })).toBeVisible();
    await expect(button("放弃这次操作")).toHaveCount(0);
    await button("查询原操作").press("Enter");
    await expect(page.getByText("暂未查到，先前请求仍可能生效，请刷新核对。")).toBeVisible();
    await expect(button("放弃这次操作")).toBeVisible();
    await checkpoint("OC07-unknown");
    await button("用原操作号重新提交").press("Enter");
    await expect(page.getByText(/已通过初审。申请状态为「初审通过，等待送核」/)).toBeVisible();
    expect(writes).toHaveLength(2);
    expect(writes[1]).toEqual(writes[0]);
    await expect(page.getByText(/申请现在没有您可以作出的决定/)).toBeVisible();
    expect(errors).toEqual([]);
  });
}

for (const width of [375, 1280]) {
  test(`OC07 · ${width} px · 恢复申请比对证件后第二位同意，换人登录看不到上一人的内容`, async ({
    page,
  }) => {
    const posts: Record<string, string>[] = [],
      seen = new Set<string>();
    const all = [...sample.recovery.papers, ...sample.recovery.enrolled].map(
      (row) => row.attachmentId,
    );
    const { button, profile, checkpoint, errors } = await openConsole(
      page,
      width,
      ["WALLET_COMPLIANCE"],
      (req, url) => {
        const path = url.pathname,
          body = req.method() === "POST" ? req.postDataJSON() : undefined;
        const unseen = all.filter((id) => !seen.has(id));
        if (path === customers && !body) return { json: sample.customers };
        if (path === "/ops/v1/wallet/recoveries" && !body) return { json: sample.recoveries };
        if (path === recovery && !body)
          return {
            json: {
              ...sample.recovery,
              unseen,
              blocked: unseen.length ? "DOCUMENTS_NOT_VIEWED" : "",
              actions: unseen.length ? ["REFUSE"] : ["AGREE", "REFUSE"],
            },
          };
        if (path === pages && body) {
          seen.add(body.attachmentId);
          return sheet("1");
        }
        if (path === `${recovery}/decisions` && body) {
          posts.push(body);
          return {
            json: receipt(body.operationId, {
              ...sample.agreed.audit,
              operationId: body.operationId,
              actor: me,
              newValue: "APPROVED",
            }),
          };
        }
        return undefined;
      },
    );
    await button("恢复申请").press("Enter");
    await button(`打开恢复申请 ${lost}`).press("Enter");
    await page.getByLabel("查看的依据编号").fill("CASE-9");
    await expect(button("同意恢复")).toHaveCount(0);
    await button("打开第 1 页，本次恢复提交的身份证明").press("Enter");
    await button("打开第 1 页，护照资料页").press("Enter");
    await expect(page.getByRole("img")).toHaveCount(2);
    await expect(button("同意恢复")).toBeVisible();
    await checkpoint("OC07-recovery");
    await button("同意恢复").press("Enter");
    await page.getByLabel("内部理由（必填）").fill("证件与开户资料一致");
    await button("下一步：核对同意恢复").press("Enter");
    await button("确认同意恢复").press("Enter");
    await expect(page.getByText(/已通过恢复申请/)).toBeVisible();
    expect(posts).toHaveLength(1);
    // The next person at this browser starts from an empty page, and with less to do.
    profile.principal = "viewer";
    profile.role = "ops-reader";
    profile.grants = ["OPS_CONTEXT", "WALLET_CUSTOMER_READ"];
    await page.reload();
    await expect(page.getByText("J*** R***")).toBeVisible();
    await expect(page.getByText(/需要钱包合规权限/)).toBeVisible();
    await expect(button(/打开申请/)).toHaveCount(0);
    await expect(page.getByText(/已通过恢复申请|操作结果待核实/)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}
