import type { MessageKey } from "@lpmm/contracts/wallet";
import { isCode, isEmail, isSecret } from "./api";

export type Field<N extends string = string> = Readonly<{
  name: N;
  label: MessageKey;
  hint?: MessageKey;
  /** A fresh secret is new to the account. A repeat must equal another field. */
  kind: "email" | "secret" | "fresh" | "repeat" | "code";
  auto: "username" | "email" | "current-password" | "new-password" | "one-time-code" | "off";
  of?: string;
  /** Left out of the form when false. Its value is then empty. */
  when?: boolean;
}>;

export const email = {
  name: "email",
  label: "form.email",
  kind: "email",
  auto: "username",
} as const satisfies Field;
export const password = {
  name: "password",
  label: "form.password",
  kind: "secret",
  auto: "current-password",
} as const satisfies Field;
/** Proves again that the owner of the session is the one asking. */
export const proof = { ...password, label: "form.loginPassword" } as const;
export const code = {
  name: "code",
  label: "form.code",
  hint: "form.codeHint",
  kind: "code",
  auto: "one-time-code",
} as const satisfies Field;

const pair = <F extends string, R extends string>(
  fresh: F,
  repeat: R,
  labels: readonly [MessageKey, MessageKey],
  hint: MessageKey,
  auto: Field["auto"],
) =>
  [
    { name: fresh, label: labels[0], hint, kind: "fresh", auto },
    { name: repeat, label: labels[1], kind: "repeat", auto, of: fresh },
  ] as const satisfies readonly Field[];

export const chosen = pair(
  "password",
  "repeat",
  ["form.password", "form.repeatPassword"],
  "form.passwordHint",
  "new-password",
);
export const renewed = pair(
  "next",
  "repeat",
  ["form.newPassword", "form.repeatNewPassword"],
  "form.passwordHint",
  "new-password",
);
// The browser would save it over the sign-in password of this site.
export const fund = pair(
  "next",
  "repeat",
  ["form.newFundPassword", "form.repeatFundPassword"],
  "form.fundPasswordHint",
  "off",
);

/** An authenticator is optional, and so is its code. */
export const otpOf = (code: string) => (code ? { otp: code } : {});

/** What the server receives. Passwords go out exactly as typed. */
export function clean(field: Field, typed: string): string {
  if (field.kind === "email") return typed.trim();
  return field.kind === "code" ? typed.replace(/\s/g, "") : typed;
}

/** What to correct before sending. The server checks everything again. */
export function flaw(
  field: Field,
  value: (name: string) => string,
  known: string | undefined,
): MessageKey | undefined {
  const text = value(field.name);
  if (text === "") return "form.required";
  switch (field.kind) {
    case "email":
      if (!isEmail(text)) return "form.emailInvalid";
      return text.toLowerCase() === known?.toLowerCase() ? "form.sameEmail" : undefined;
    case "code":
      return isCode(text) ? undefined : "form.codeInvalid";
    case "repeat":
      return text === value(`${field.of}`) ? undefined : "form.repeatDiffers";
    default:
      if (!isSecret(text)) return "form.secretInvalid";
      if (field.kind === "secret") return undefined;
      return [...text.trim()].length < 8 ||
        [known, value("email")].some((name) => name?.toLowerCase() === text.toLowerCase())
        ? "form.passwordWeak"
        : undefined;
  }
}
