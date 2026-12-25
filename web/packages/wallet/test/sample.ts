import { afterEach, vi } from "vitest";
import type { CallName, Gateway, Input, Output } from "../src/api";
import { createLinks } from "../src/links";
import type { Session } from "../src/session";

export const account: Session = {
  uid: "U0001",
  email: "customer@example.test",
  emailVerified: true,
  locale: "en-US",
  csrf: "A".repeat(43),
  expiresAt: "2099-01-01T00:00:00.000Z",
  identityRevision: "3",
  fundPasswordSet: true,
  totpEnabled: true,
  kycStatus: "ACTIVE",
  registeredAt: "2026-12-01T02:00:00.000Z",
  scope: "FULL",
};
export const token = "T".repeat(43);

type Answers = {
  [N in CallName]?: (input: Input<N>, session?: Session) => Output<N> | Promise<Output<N>>;
};

/** A gateway that answers from this test. An unexpected call fails it. */
export function gatewayOf(session: Session | null, answers: Answers = {}) {
  const call = vi.fn(async (name: CallName, input: unknown, by?: Session) => {
    const answer = answers[name] as ((input: unknown, by?: Session) => unknown) | undefined;
    if (!answer) throw new Error(`unexpected ${name}`);
    return answer(input, by);
  });
  return {
    now: vi.fn(() => Date.now()),
    read: vi.fn<Gateway["read"]>(async () => session),
    signOut: vi.fn<Gateway["signOut"]>(async () => {}),
    call: call as typeof call & Gateway["call"],
    upload: vi.fn<Gateway["upload"]>(async () => {
      throw new Error("unexpected upload");
    }),
    history: vi.fn<Gateway["history"]>(async () => {
      throw new Error("unexpected history");
    }),
  };
}

let life = new AbortController();
afterEach(() => {
  life.abort();
  life = new AbortController();
});
/** The links of one page. The next test starts without it. */
export const linksOf = () => createLinks(life.signal);
