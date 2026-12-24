import { expect, test } from "vitest";
import {
  chosen,
  clean,
  code,
  email,
  type Field,
  flaw,
  fund,
  otpOf,
  password,
  renewed,
} from "../../src/fields";

const check = (field: Field, values: Record<string, string>, known?: string) =>
  flaw(field, (name) => values[name] ?? "", known);

test("空值、邮箱、动态码与过长密码在发送前指出", () => {
  for (const field of [email, password, code, ...chosen, ...renewed, ...fund])
    expect(check(field, {})).toBe("form.required");
  expect(check(email, { email: "nobody" })).toBe("form.emailInvalid");
  expect(check(email, { email: "A@Example.test" }, "a@example.test")).toBe("form.sameEmail");
  expect(check(email, { email: "b@example.test" }, "a@example.test")).toBeUndefined();
  expect(check(code, { code: "12345" })).toBe("form.codeInvalid");
  expect(check(code, { code: "012345" })).toBeUndefined();
  expect(check(password, { password: "a".repeat(129) })).toBe("form.secretInvalid");
  // An old password may be shorter than the present rule.
  expect(check(password, { password: "short" })).toBeUndefined();
});

test("新密码至少八个字符，首尾空格不计，不能与邮箱相同，两次须一致", () => {
  const [fresh, repeat] = chosen;
  const weak = "form.passwordWeak";
  for (const [password, expected] of [
    ["1234567", weak],
    ["1234567 ", weak],
    ["密码密码密码密", weak],
    ["12345678", undefined],
    ["A@EXAMPLE.test", weak],
    [`a${String.fromCharCode(7)}aaaaaaa`, "form.secretInvalid"],
  ] as const)
    expect(check(fresh, { password, email: "a@example.test" }), password).toBe(expected);
  expect(check(fresh, { password: "me@example.test" }, "ME@example.test")).toBe(weak);
  expect(check(repeat, { password: "12345678", repeat: "12345678 " })).toBe("form.repeatDiffers");
  expect(check(repeat, { password: "12345678", repeat: "12345678" })).toBeUndefined();
  expect(check(renewed[1], { next: "12345678", repeat: "12345678" })).toBeUndefined();
});

test("邮箱去掉首尾空格，动态码去掉分组空格，密码原样发送，资金密码不交给浏览器保存", () => {
  expect(clean(email, " a@example.test ")).toBe("a@example.test");
  expect(clean(code, "123 456")).toBe("123456");
  expect(clean(password, " a b ")).toBe(" a b ");
  expect(otpOf("")).toEqual({});
  expect(otpOf("123456")).toEqual({ otp: "123456" });
  expect(fund.map((field) => field.auto)).toEqual(["off", "off"]);
});
