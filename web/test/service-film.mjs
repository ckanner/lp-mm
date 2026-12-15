// Disposable business screens only. Authentication happens off camera.
import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";

const chapters = [
  ["客户询价", "选择 BTC/USDT，输入买入数量 0.05 BTC，获取本次报价。"],
  ["确认成交", "买入单价为 70,070 USDT，订单金额为 3,503.5 USDT。"],
  ["按原号查单", "用客户订单号查回同一笔成交，核对订单和成交编号。"],
  ["运营查账", "通过客户订单号查到交易明细和对应的履约单。"],
  ["登记收款", "选取已核实的收款凭据，核对 3,503.5 USDT 入账。"],
  ["登记付款", "核对收款方和 0.05 BTC 的付款凭据。这里只登记已发生的付款。"],
  ["核销收款", "收款核销后仍待交付，3,503.5 USDT 的授信占用继续保留。"],
  ["核销交付", "交付核销后履约单关闭，占用归零。当天累计成交额保持不变。"],
  ["调整授信", "将模拟客户授信从 200,000 调整至 150,000，检查操作回执。"],
];
export const filming = process.env.LPMM_FILM === "1";
let cdp;
let chapter = 0;
const frames = [];
function frame(data) {
  const id = frames.length;
  assert(id < 1200 && chapter > 0);
  writeFileSync(`film/${id}.jpg`, Buffer.from(data, "base64"));
  frames.push([chapter, Date.now()]);
}
async function still() {
  const { data } = await cdp.send("Page.captureScreenshot", { format: "jpeg", quality: 92 });
  frame(data);
}
export async function begin(page, id) {
  if (!filming) return;
  await page.getByLabel("密码", { exact: true }).waitFor({ state: "detached" });
  await page.locator("button:visible").filter({ hasText: "退出" }).first().waitFor();
  if (!frames.length) mkdirSync("film", { mode: 0o700 });
  const stream = await page.context().newCDPSession(page);
  cdp = stream;
  stream.on("Page.screencastFrame", ({ data, sessionId }) => {
    if (cdp === stream) {
      frame(data);
      void stream.send("Page.screencastFrameAck", { sessionId }).catch(() => {});
    }
  });
  chapter = id;
  await still();
  await stream.send("Page.startScreencast", { format: "jpeg", quality: 92, everyNthFrame: 1 });
}
export async function scene(id) {
  if (!cdp) return;
  await delay(240);
  await still();
  chapter = id;
}
export async function finish() {
  if (!cdp) return;
  await delay(420);
  await still();
  await cdp.send("Page.stopScreencast");
  const last = cdp;
  cdp = undefined;
  await last.detach();
}
export async function click(button) {
  if (!cdp) return button.press("Enter");
  await button.scrollIntoViewIfNeeded();
  await button.evaluate((target) => {
    const rect = target.getBoundingClientRect();
    const mark = document.createElement("div");
    Object.assign(mark.style, {
      position: "fixed",
      left: `${rect.left + rect.width / 2 - 14}px`,
      top: `${rect.top + rect.height / 2 - 14}px`,
      zIndex: "2147483647",
      pointerEvents: "none",
      border: "3px solid #ff9135",
      borderRadius: "50%",
      width: "28px",
      height: "28px",
      backgroundColor: "#ffae4140",
      boxShadow: "0 0 0 2px #fff",
    });
    document.body.append(mark);
    setTimeout(() => mark.remove(), 360);
  });
  await delay(95);
  await still();
  await button.click();
}
export async function captions(browser) {
  if (!filming) return;
  assert(!cdp);
  const page = await browser.newPage({ viewport: { width: 1440, height: 104 } });
  for (const [index, [title, detail]] of chapters.entries()) {
    const n = index + 1;
    assert(frames.some(([id]) => id === n));
    await page.setContent(`<!doctype html><html lang="zh"><style>
    *{box-sizing:border-box}body{margin:0;font:24px/1.4 "PingFang SC",sans-serif;background:#081726;color:#f1f6fa}
    main{height:100px;display:flex;align-items:center;gap:24px;padding:0 34px;padding-right:34px}
    b{font-size:25px;color:#63e6c7}span{font-weight:600}small{font:600 15px/1.6 "PingFang SC",sans-serif;text-align:right;color:#adc4dc;margin-left:auto}
    footer{height:4px;background:#294661}div{height:4px;background:#63e6c7}</style>
    <main><b>0${n}</b><span>${title}</span>${detail}<small>LP-MM<br>本机模拟 · 隔离库</small></main>
    <footer><div style="width:${(100 * n) / chapters.length}%"></div></footer></html>`);
    await page.screenshot({ path: `film/title${n}.png` });
  }
  await page.close();
  writeFileSync("film/timeline.json", JSON.stringify(frames));
}
