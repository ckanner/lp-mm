import { type Gateway, type Session, WalletFailure } from "@lpmm/wallet/session";

// Offline review states. No balance, address or real person appears here.
const active: Session = {
  uid: "SAMPLE-0001",
  email: "customer@example.test",
  emailVerified: true,
  locale: "zh-CN",
  csrf: "sample-only-not-a-token",
  expiresAt: "2099-01-01T00:00:00.000Z",
  identityRevision: "1",
  fundPasswordSet: false,
  totpEnabled: false,
  kycStatus: "ACTIVE",
  registeredAt: "2026-12-01T02:00:00.000Z",
  scope: "FULL",
};
const cases: Readonly<Record<string, Partial<Session>>> = {
  active: {},
  unverified: { emailVerified: false, kycStatus: "UNSUBMITTED" },
  onboarding: { kycStatus: "PENDING_INTERNAL" },
  recovery: { scope: "RECOVERY" },
  suspended: { kycStatus: "SUSPENDED" },
};

export function sampleGateway(name: string | null): Gateway {
  const chosen = name === "offline" ? {} : cases[name ?? ""];
  let session = chosen ? { ...active, ...chosen } : null;
  let offline = name === "offline";
  return {
    now: Date.now,
    // Nothing is stored here, and nothing can be changed.
    async call(name) {
      throw new WalletFailure(name.startsWith("read") ? "NOT_FOUND" : "UNAVAILABLE");
    },
    async read() {
      if (offline) {
        offline = false;
        throw new WalletFailure("UNAVAILABLE");
      }
      return session;
    },
    async upload() {
      throw new WalletFailure("UNAVAILABLE");
    },
    async history() {
      throw new WalletFailure("UNAVAILABLE");
    },
    async signOut() {
      session = null;
    },
  };
}
