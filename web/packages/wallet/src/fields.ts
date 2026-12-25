import type { MessageKey } from "@lpmm/contracts/wallet";
import { isCode, isEmail, isSecret } from "./api";

type Basis<N extends string> = Readonly<{
  name: N;
  label: MessageKey;
  hint?: MessageKey;
  auto: "username" | "email" | "current-password" | "new-password" | "one-time-code" | "off";
  /** Left out of the form when false. Its value is then empty. */
  when?: boolean;
  /** Typed anew for every request, whatever the answer. */
  once?: boolean;
  mode?: "decimal";
}>;
type Kind = Readonly<
  // A fresh secret is new to the account. A repeat must equal another field.
  | { kind: "email" | "secret" | "fresh" | "repeat" | "code"; of?: string }
  // Not a secret. The contract says what fits.
  | {
      kind: "text";
      clean: (typed: string) => string;
      fits: (text: string) => boolean;
      wrong: MessageKey;
    }
  | { kind: "choice"; options: readonly (readonly [string, MessageKey])[] }
>;
export type Field<N extends string = string> = Basis<N> & Kind;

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
  once: true,
} as const satisfies Field;
/** Moves funds, or says where to. The browser must not save it. */
export const fundProof = {
  name: "fund",
  label: "page.fundPassword",
  kind: "secret",
  auto: "off",
  once: true,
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
  if (field.kind === "text") return field.clean(typed);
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
    case "text":
      return field.fits(text) ? undefined : field.wrong;
    case "choice":
      return undefined;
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
