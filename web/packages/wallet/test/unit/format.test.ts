import { expect, test } from "vitest";
import { formatLeft, formatMoney, formatTime } from "../../src/format";

test("金额按币种精度补零并分组，不经浮点", () => {
  expect(formatMoney("90071992547409931234.5", "USD")).toBe("90,071,992,547,409,931,234.50 USD");
  expect(formatMoney("1000.000001", "USDT")).toBe("1,000.000001 USDT");
  expect(() => formatMoney("0.001", "USD")).toThrow();
  expect(() => formatMoney("1e3", "USD")).toThrow();
});

test("时间按语言显示并带时区", () => {
  const at = "2026-12-23T16:30:00.000Z";
  expect(formatTime(at, "zh-CN", "Asia/Hong_Kong")).toBe("2026年12月24日 00:30 GMT+8");
  expect(formatTime(at, "en-US", "UTC")).toBe("Dec 23, 2026, 16:30 UTC");
  expect(formatTime(at, "en-US")).toMatch(/2026/);
});

test("剩余时间不足一小时只写分秒", () => {
  expect([0, 9, 60, 3599, 3600, 86399].map(formatLeft)).toEqual([
    "0:00",
    "0:09",
    "1:00",
    "59:59",
    "1:00:00",
    "23:59:59",
  ]);
});
