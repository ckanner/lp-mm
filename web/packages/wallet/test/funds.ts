import type { ProblemCode } from "@lpmm/contracts/wallet";
import type { CallName, Input, Output } from "../src/api";

type Saved = Output<"addBeneficiary">;
type Target = Input<"sendBeneficiaryMail">;
type Handlers = { [N in CallName]?: (input: Input<N>) => Output<N> };

export const code = "123456";
export const fundPassword = "fund battery staple";
export const address = "TJRyWwFs9wTFGZg3JbrVriFbNfCug5tDeC";
export const checksummed = "0x52908400098527886E0F7030069857D2E4169EE7";
export const overview: Output<"readAssets"> = {
  items: [
    { currency: "USD", available: "1250.50", frozen: "100.00", held: "7.25" },
    { currency: "USDT", available: "320.123456", frozen: "0.000000", held: "0.000000" },
  ],
  estimatedUsd: "1670.62",
  asOf: "2026-12-24T01:00:00.000Z",
};
export const wire = {
  holderName: "Ada Lovelace",
  bankName: "Example Bank",
  bankAddress: "1 Example Street, New York",
  accountNumber: "9900112233",
  routingNumber: "021000021",
  swiftCode: "EXMPUS33",
  reference: "REF-0001",
};
export const chains = [
  { network: "ERC20", address: checksummed, minimum: "10.000000", confirmations: 12 },
  { network: "TRC20", address, minimum: "1.000000", confirmations: 20 },
  {
    network: "SOL",
    address: "7EqQdEULxWcraVx3mXKFjc84LhCkMGZCkRuDpvcMwJeK",
    minimum: "1.000000",
    confirmations: 32,
  },
];

const joined = (text: string) => text.normalize("NFC").trim().replace(/\s+/g, " ");
/** The normalized target of the contract, with and without holder and bank. */
function keysOf(target: Target) {
  if ("chain" in target) {
    const { network, address } = target.chain;
    const key = JSON.stringify([network, network === "ERC20" ? address.toLowerCase() : address]);
    return { rail: network, key, full: key, holderName: "", bankName: "", number: address };
  }
  const { rail, holderName, bankName, accountNumber, routingNumber, swiftCode } = target.bank;
  const bank = routingNumber ?? swiftCode?.toUpperCase().padEnd(11, "X");
  const names = [joined(holderName), joined(bankName)] as const;
  const key = JSON.stringify([rail, accountNumber, bank]);
  const full = JSON.stringify([key, ...names]);
  return { rail, key, full, holderName: names[0], bankName: names[1], number: accountNumber };
}

/**
 * The payout methods of one customer, by the rules of the contract. Every answer is
 * judged in the order of the server: a replay first, then the secrets, then the target.
 */
export function fundsServer(refuse: (code: ProblemCode) => Error) {
  const letters = new Map<string, string>();
  const digests = new Map<string, string>();
  const used = new Set<string>();
  let count = 0;
  const funds = {
    overview,
    instructions: { wire, chains } as Output<"readDepositInstructions">,
    saved: [] as Saved[],
    /** The codes that an authenticator shows. Each is good for one use. */
    codes: [code] as string[],
    once: false,
    /** Rows on one page. */
    size: 20,
    /** The letter that was sent last. */
    token: "",
    resendAt: () => new Date(Date.now() + 60000).toISOString(),
    /** Accepted before this page was opened. */
    keep(label: string, target: Omit<Target, "label"> | Record<string, unknown>) {
      const { rail, holderName, bankName, number } = keysOf({ label, ...target } as Target);
      const row: Saved = {
        beneficiaryId: `B${++count}`,
        label,
        currency: holderName ? "USD" : "USDT",
        rail,
        holderName,
        bankName,
        displayTarget: `****${number.slice(-4)}`,
        verified: false,
        createdAt: "2026-12-24T02:00:00.000Z",
      };
      funds.saved.push(row);
      digests.set(row.beneficiaryId, keysOf({ label, ...target } as Target).key);
      return row;
    },
  };
  const listed = () => funds.saved.filter((row) => row.deletedAt === undefined);
  const handlers = {
    readAssets: () => funds.overview,
    readDepositInstructions: () => funds.instructions,
    readBeneficiaries({ cursor }) {
      const { size } = funds;
      const from = Number(cursor?.slice(4) ?? 0);
      const items = listed().slice(from, from + size);
      return { items, nextCursor: from + size < listed().length ? `next${from + size}` : "" };
    },
    sendBeneficiaryMail(target) {
      funds.token = `letter${++count}`.padEnd(43, "x");
      letters.set(funds.token, keysOf(target).full);
      return { resendAt: funds.resendAt() };
    },
    addBeneficiary(input) {
      const { clientBeneficiaryId, label, otp, mailToken } = input;
      const { key, full } = keysOf(input);
      const before = funds.saved.find((row) => row.clientBeneficiaryId === clientBeneficiaryId);
      if (before) {
        if (digests.get(clientBeneficiaryId) === `${label} ${full}`) return before;
        throw refuse("CONFLICT");
      }
      if (!funds.codes.includes(otp) || used.has(otp)) throw refuse("OTP_INVALID");
      if (funds.once) used.add(otp);
      if (input.fundPassword !== fundPassword) throw refuse("FUND_PASSWORD_INVALID");
      if (letters.get(mailToken) !== full) throw refuse("TOKEN_INVALID");
      if (listed().some((row) => digests.get(row.beneficiaryId) === key))
        throw refuse("BENEFICIARY_EXISTS");
      letters.delete(mailToken);
      const row = { ...funds.keep(label, input), clientBeneficiaryId };
      funds.saved.splice(-1, 1, row);
      digests.set(clientBeneficiaryId, `${label} ${full}`);
      return row;
    },
    lookupBeneficiary({ clientBeneficiaryId }) {
      const row = funds.saved.find((one) => one.clientBeneficiaryId === clientBeneficiaryId);
      if (!row) throw refuse("NOT_FOUND");
      return row;
    },
    deleteBeneficiary({ beneficiaryId }) {
      const at = funds.saved.findIndex(
        (row) => row.beneficiaryId === beneficiaryId && row.deletedAt === undefined,
      );
      const row = funds.saved[at];
      if (!row) throw refuse("NOT_FOUND");
      funds.saved[at] = { ...row, deletedAt: "2026-12-24T03:00:00.000Z" };
      return {};
    },
  } satisfies Handlers;
  return { funds, handlers };
}
