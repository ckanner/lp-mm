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
