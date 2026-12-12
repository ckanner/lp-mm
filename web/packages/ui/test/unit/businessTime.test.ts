import { expect, test } from "vitest";
import { businessTime, utcTime } from "../../src/BusinessTime";

test("业务时区按所在日期适用夏令时，零点、毫秒和未知时点不混用", () => {
  const ny = businessTime("America/New_York");
  expect(ny.at("2026-03-08T06:59:59.999Z")).toBe("2026-03-08 01:59:59.999 America/New_York");
  expect(ny.at("2026-03-08T07:00:00.000Z")).toBe("2026-03-08 03:00:00.000 America/New_York");
  expect(utcTime.at("2026-01-01T00:00:00.123Z")).toBe("2026-01-01 00:00:00.123 UTC");
  expect(utcTime.at(null)).toBe("未知");
  expect(utcTime.at("未知")).toBe("未知");
});
