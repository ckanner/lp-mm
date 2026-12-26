import { expect, test } from "@playwright/test";
import { wide } from "../opsBusiness";
import { bothKeys, positionRisk, sameKeyTrace } from "../positionTrace";
import { openConsole } from "./consoleJourney";

for (const [width, role] of [
  [390, "ops-reader"],
  [1280, "operator"],
] as const) {
  test(`T39 · ${width} · ${role} · 无告警按外单穿透，未关联可返回，收回详情权后只留原号`, async ({
    page,
  }) => {
    const traces: string[] = [];
    const { profile, errors, button, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ", "EXTERNAL_READ"],
      (request, url) => {
        if (request.method() !== "GET" || url.search) return;
        if (url.pathname === "/ops/v1/risk") {
          if (!traces.length) return { json: positionRisk() };
          if (traces.length === 1) return { json: positionRisk("H-8011", "R-8") };
          return { json: positionRisk("H-8002", "H-8002") };
        }
        if (url.pathname === "/ops/v1/traces/H-8002") {
          traces.push(url.pathname);
          return { json: traces.length === 1 ? bothKeys() : sameKeyTrace };
        }
        if (url.pathname !== "/ops/v1/traces/H-8011") return;
        traces.push(url.pathname);
        return { status: 404, json: { code: "NOT_FOUND", requestId: "unlinked" } };
      },
    );
    await expect(page.getByText("当前无告警记录")).toBeVisible();
    if (role === "ops-reader") {
      profile.role = role;
      profile.authorizationVersion = "4";
      await page.reload();
    }
    await expect(page.locator(".access-header")).toContainText(
      role === "ops-reader" ? "内部只读" : "运营操作",
    );
    const card = page.locator(".position-card"),
      balances = page.getByRole("table", { name: "各币种头寸与保证金" }),
      link = button("查看外单 H-8002");
    await expect(link).toBeVisible();
    await expect(card.getByRole("heading")).toHaveText("EUR/USD");
    await expect(card).toContainText("状态待核实 · 只查原单，不重发");
    await expect(card).toContainText("原到期 2026-12-12 20:59:00.000 Asia/Hong_Kong");
    await card.locator("summary").press("Enter");
    await expect(card).toContainText("2026-12-12 20:59:01.000 Asia/Hong_Kong");
    await expect(card.locator(".position-stats strong")).toHaveText([
      "600 EUR",
      "600 EUR",
      "0 EUR",
    ]);
    await expect(balances.locator("td")).toHaveText([
      "600",
      "未知",
      "未知",
      "-400",
      "未知",
      "1,000",
      "未知",
    ]);
    await expect(button("穿透 H-8002")).toHaveCount(0);
    await checkpoint("T39-position");
    await link.press("Enter");
    const fx = page.getByRole("region", { name: "交易腿 L-2088-FX" });
    await expect(fx).toContainText("本机回报索引 FIX-41");
    await expect(page.getByRole("searchbox")).toHaveValue("H-8002");
    await expect(page.locator(".ops-fill mark")).toHaveCount(0);
    const target = fx.locator(".ops-heading mark");
    await expect(target).toHaveText("H-8002");
    await button("定位首个匹配项").press("Enter");
    await expect(target).toBeInViewport();
    await expect(button("核查外单 H-8002")).toHaveCount(0);
    await expect(page.getByText("尚无可见的入账分录")).toBeVisible();
    await button("返回敞口").press("Enter");
    await expect(page.getByText(/风险规则 R-8/)).toBeVisible();
    await expect(button("穿透 R-8")).toHaveCount(0);
    await button("查看外单 H-8011").press("Enter");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByRole("heading", { name: /客户订单/ })).toHaveCount(0);
    await button("返回敞口").press("Enter");
    await expect(link).toBeVisible();
    await expect(button("穿透 H-8002")).toBeVisible();
    await expect(balances.locator("td")).toHaveText([
      "600",
      "未知",
      "未知",
      "-400",
      "未知",
      "1,000",
      "未知",
    ]);
    await button("穿透 H-8002").press("Enter");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByText(/O-2088|H-7016|V-418/)).toHaveCount(0);
    const manual = page.getByRole("searchbox");
    await expect(manual).toHaveValue("H-8002");
    await expect(manual).toHaveAccessibleDescription(/仅按外单号.*查询链路.*所有编号/);
    await manual.press("Enter");
    await expect(page.getByRole("heading", { name: /客户订单.*O-2088/ })).toBeVisible();
    await expect(page.locator(".ops-fill mark")).toHaveText("H-8002");
    await expect(button("核查外单 H-7016")).toBeVisible();
    await expect(manual).not.toHaveAccessibleDescription(/仅按外单号/);
    await button("返回敞口").press("Enter");
    await expect(link).toBeVisible();
    profile.grants = ["OPS_CONTEXT", ...wide, "RISK_READ"];
    profile.authorizationVersion = "5";
    await page.reload();
    await expect(card.getByText("外单 H-8002", { exact: true })).toBeVisible();
    await expect(page.getByText("关联编号 H-8002")).toBeVisible();
    await expect(link).toHaveCount(0);
    await expect(button("穿透 H-8002")).toHaveCount(0);
    await expect(button("订单穿透")).toBeVisible();
    expect(traces).toEqual([
      "/ops/v1/traces/H-8002",
      "/ops/v1/traces/H-8011",
      "/ops/v1/traces/H-8002",
      "/ops/v1/traces/H-8002",
    ]);
    expect(errors).toEqual([]);
  });
}

for (const width of [390, 1280]) {
  test(`L07 · ${width} · 美元多空只提示本次快照，回落后轮询自动解除`, async ({ page }) => {
    const frames = [
      ["100", "LONG", "多头"],
      ["99.99", "", ""],
      ["-100", "SHORT", "空头"],
      ["-99.99", "", ""],
      ["-100", "SHORT", "空头"],
    ] as const;
    // Change the service state only after inspecting the previous snapshot.
    // A slow screenshot or accessibility pass cannot consume the next case.
    await page.clock.install();
    let selected = 0;
    let revision = 0;
    const seen = new Set<number>();
    let deniedReads = 0;
    const { errors, button, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ"],
      (request, url) => {
        if (request.method() !== "GET" || url.pathname !== "/ops/v1/risk" || url.search) return;
        if (selected === frames.length) {
          deniedReads++;
          return { status: 403, json: { code: "FORBIDDEN", requestId: "risk-denied" } };
        }
        const frame = frames[selected];
        if (!frame) return;
        const [net, code, side] = frame;
        const asOf = `2026-12-12T13:00:0${selected}.000Z`;
        seen.add(selected);
        revision++;
        return {
          json: {
            ...positionRisk(),
            revision: String(revision),
            asOf,
            serverTime: asOf,
            source: "LEDGER",
            positions: [],
            aggregate: { asset: "USD", exposure: "0", limit: null, combined: "0" },
            balances: [
              {
                asset: "USD",
                net,
                bank: net,
                venue: null,
                broker: null,
                margin: null,
                custody: null,
                client: null,
              },
            ],
            alerts: code
              ? [
                  {
                    id: `USD-${code}`,
                    source: "美元净敞口",
                    text: `美元净${side} 100 USD 已达到至少一条法币报价规则的上限。相应规则暂停增加${side}，减仓仍须通过其余检查。`,
                    since: asOf,
                    observedOnly: true,
                    reference: `USD_${code}`,
                  },
                ]
              : [],
          },
        };
      },
    );
    const alerts = page.getByRole("region", { name: "风险告警" });
    const recorded = page
      .getByRole("table", { name: "各币种头寸与保证金" })
      .getByRole("cell")
      .first();
    for (const [index, [net, code, side]] of frames.entries()) {
      selected = index;
      if (index === 2) await button("刷新风险").press("Enter");
      else if (index) await page.clock.fastForward(2_000);
      await expect(recorded).toHaveText(net);
      if (code) {
        await expect(alerts).toContainText(`美元净${side} 100 USD`);
        await expect(alerts).toContainText(
          `本次快照 2026-12-12 21:00:0${index}.000 Asia/Hong_Kong`,
        );
        await expect(alerts).not.toContainText(/始于|关联编号|风险规则 R-/);
        await expect(alerts.getByRole("button")).toHaveCount(0);
        if (index === 0) await checkpoint("L07-usd");
      } else {
        await expect(alerts).toHaveText("当前无告警记录");
      }
    }
    expect([...seen]).toEqual([0, 1, 2, 3, 4]);
    selected = frames.length;
    await page.clock.fastForward(2_000);
    await expect(page.getByText("会话或授权已失效，请重新登录。")).toBeVisible();
    await expect(page.getByText(/美元净空头/)).toHaveCount(0);
    await expect(alerts).toHaveCount(0);
    await expect(recorded).toHaveCount(0);
    await page.clock.fastForward(60_000);
    expect(deniedReads).toBe(1);
    expect(errors).toEqual([]);
  });
}
