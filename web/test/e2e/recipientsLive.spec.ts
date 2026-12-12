import { expect, test } from "@playwright/test";
import sample from "../fixtures/registry.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

const address = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4";
test.use({ trace: "off", screenshot: "off", video: "off" });
for (const width of widths) {
  test(`BG04 · ${width} px · 收款白名单、自有目标校验、登记与停用复核`, async ({ page }) => {
    const submitted: Record<string, string>[] = [];
    const grants = [...wide, "REGISTRY_READ", "BENEFICIARY_READ", "RECIPIENT_MANAGE"];
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      grants,
      (req, url) => {
        const path = url.pathname;
        if (req.method() === "GET") {
          if (path === "/ops/v1/dictionaries") return { json: sample.dictionaries };
          if (path === "/ops/v1/recipients") {
            const item = {
              id: "test-payee",
              ownerKind: "OWN",
              party: "",
              currency: "BTC",
              channel: "BITCOIN",
              network: "BITCOIN",
              address,
              version: String(submitted.length),
              updatedAt: sample.recipients.items[0]?.updatedAt,
              status: submitted.length === 1 ? "ACTIVE" : "DISABLED",
            };
            const rows =
              url.searchParams.get("id") === "test-payee"
                ? [item]
                : submitted.length
                  ? [item, ...sample.recipients.items]
                  : sample.recipients.items;
            return { json: { ...sample.recipients, items: rows } };
          }
        }
        if (req.method() === "POST" && path === "/ops/v1/recipients") {
          const command = req.postDataJSON(),
            { operationId, reason, id } = command;
          submitted.push(command);
          return {
            json: {
              operationId,
              status: "APPLIED",
              revision: "5",
              audit: {
                section: "recipients",
                kind: "RECIPIENT_MANAGE",
                operationId,
                actor: "finance",
                reason,
                oldValue: submitted.length === 1 ? "" : "ACTIVE",
                newValue: submitted.length === 1 ? "ACTIVE" : "DISABLED",
                effectiveAt: new Date().toISOString(),
                currency: "",
                version: String(submitted.length),
                resourceId: id,
              },
            },
          };
        }
        return undefined;
      },
    );
    await button("收款白名单").press("Enter");
    await expect(page.getByText("•••• 1234")).toBeVisible();
    await button("新增收款方").press("Enter");
    await page.getByLabel("客户机构编号").pressSequentially("client");
    await expect(page.getByLabel("客户机构编号")).toHaveValue("client");
    await page.getByLabel("核验依据编号").fill("proof-previous");
    await page.getByLabel("操作原因").fill("先前客户");
    await page.getByLabel("收款方归属").selectOption("OWN");
    await expect(page.getByLabel("核验依据编号")).toHaveValue("");
    await expect(page.getByLabel("客户机构编号")).toHaveCount(0);
    await page.getByLabel("收款方编号").fill("test-payee");
    await page.getByLabel("收款币种").selectOption("BTC");
    await page.getByLabel("链或银行通道").selectOption("BITCOIN");
    await page.getByLabel("链上地址").fill(`${address.slice(0, -1)}0`);
    const proof = "evidence-1",
      reason = "已核实归属和网络";
    const fill = async () => {
      await page.getByLabel("核验依据编号").fill(proof);
      await page.getByLabel("操作原因").fill(reason);
    };
    await fill();
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(button("复核新增收款方")).toBeDisabled();
    await page.getByLabel("链上地址").fill(address);
    await button("复核新增收款方").press("Enter");
    await expect(button("返回修改")).toBeFocused();
    expect(submitted).toHaveLength(0);
    await checkpoint("BG04-review");
    await button("确认新增收款方").press("Enter");
    await expect(page.getByText(address, { exact: true })).toBeVisible();
    expect(submitted).toEqual([
      {
        operationId: expect.any(String),
        action: "CREATE",
        expectedVersion: "0",
        reason,
        proof,
        id: "test-payee",
        ownerKind: "OWN",
        channel: "BITCOIN",
        network: "BITCOIN",
        currency: "BTC",
        address,
      },
    ]);
    await fill();
    await button("复核停用收款方").press("Enter");
    expect(submitted).toHaveLength(1);
    await button("确认停用收款方").press("Enter");
    await expect(page.getByText(/已停用，不能用于/)).toBeVisible();
    expect(submitted[1]).toEqual({
      operationId: expect.any(String),
      action: "DISABLE",
      expectedVersion: "1",
      id: "test-payee",
      reason,
      proof,
    });
    await checkpoint("BG04-disabled");
    profile.role = "ops-reader";
    profile.principal = "reader";
    profile.grants = ["OPS_CONTEXT", "BENEFICIARY_READ", ...wide];
    await page.reload();
    await expect(page.getByText(/已停用，不能用于/)).toBeVisible();
    await button(/payee.*client/).press("Enter");
    await expect(page.getByText("•••• 1234")).toBeVisible();
    await expect(button(/复核|新增/)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}
