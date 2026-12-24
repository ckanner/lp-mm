import { render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { Qr } from "../../src/Qr";

test("二维码在本页画出，内容只成为图形，不请求也不写进文档", () => {
  const fetched = vi.spyOn(globalThis, "fetch");
  const value = "otpauth://totp/Example:customer?secret=JBSWY3DPEHPK3PXP";
  const { container, rerender } = render(<Qr value={value} title="scan" />);
  expect(screen.getByRole("img", { name: "scan" })).toBeVisible();
  const [, drawn] = container.querySelectorAll("path");
  const shape = drawn?.getAttribute("d");
  expect(shape?.length).toBeGreaterThan(1000);
  expect(container.innerHTML).not.toContain("JBSWY3DPEHPK3PXP");
  expect(container.querySelector("image, [src], [href]")).toBeNull();
  rerender(<Qr value={`${value}A`} title="scan" />);
  expect(container.querySelectorAll("path")[1]?.getAttribute("d")).not.toBe(shape);
  expect(fetched).not.toHaveBeenCalled();
});
