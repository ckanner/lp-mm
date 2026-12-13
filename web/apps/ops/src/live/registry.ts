import { read, requireShape } from "@lpmm/contracts/operations";
import * as wire from "@lpmm/contracts/registry";
import { validID } from "@lpmm/contracts/session";
import { fiat } from "@lpmm/operations/settlement";
import type { Access } from "@lpmm/session/identity";
import { distinct, validProof } from "./Items";

type Kind = wire.Entry["kind"];
type Basic = { proof: string; reason: string; expectedVersion: string };
type Dictionary = {
  page: "dictionaries";
  input: Basic & {
    kind: Kind;
    code: string;
    action: "CREATE" | "RENAME" | "DISABLE";
    channelType?: string;
    name?: string;
  };
};
type Account = {
  page: "accounts";
  row: wire.Preview | wire.Ledger;
  input: Basic & wire.Dimensions & { action: "CREATE" | "DISABLE" };
};
type External = {
  page: "externals";
  input: Basic &
    (
      | {
          action: "CREATE";
          id: string;
          name: string;
          provider: string;
          kind: wire.External["kind"];
          accountAlias: string;
          assets: string[];
          bank?: wire.Bank;
        }
      | { action: "DISABLE"; id: string }
      | { action: "REVEAL"; target: "EXTERNAL"; id: string }
    );
  row?: wire.External;
};
export type Registration = { kind: "registry" } & (Dictionary | Account | External);
export type Directory = Registration["page"];
export const grants = {
  dictionaries: "DICTIONARY_MANAGE",
  accounts: "ACCOUNT_MANAGE",
  externals: "EXTERNAL_MANAGE",
};
export const codes = {
  ENTITY: "法人主体",
  VENUE: "场所",
  CHANNEL: "链和银行通道",
  CURRENCY: "币种",
};
export const kinds = { BANK: "银行账户", CEX: "CEX 账户", BROKER: "外汇经纪商账户" };
export const roles = {
  CLIENT: "客户往来户",
  TRADING: "交易户",
  FEE: "费用户",
  EQUITY: "权益户",
  VENUE: "场所户",
  BANK: "银行户",
  BROKER_POSITION: "经纪商头寸户",
  BROKER_MARGIN: "经纪商保证金户",
  MARGIN: "客户预存户",
  BROKER: "历史经纪商户",
};
export { fiat };
export const titles = { ACTIVE: "启用", DISABLED: "停用" };
export const dictionaryKey = (row: { kind: string; code: string }) => `${row.kind}:${row.code}`;
export const ledgerKey = (row: { ledgerKey: string; currency: string }) =>
  `${row.ledgerKey}:${row.currency}`;
// Codes may contain colons. Dictionary kind is the first part; ledger currency is the last.
export function registryLocation(page: Directory, key: string) {
  if (!key) return { id: "", kind: "", currency: "" };
  if (page === "dictionaries") {
    const colon = key.indexOf(":");
    const kind = key.slice(0, colon),
      id = key.slice(colon + 1);
    requireShape(colon > 0 && Object.hasOwn(codes, kind) && wire.codePattern.test(id));
    return { id, kind, currency: "" };
  }
  if (page === "accounts") {
    const colon = key.lastIndexOf(":");
    const id = key.slice(0, colon),
      currency = key.slice(colon + 1);
    requireShape(colon > 0 && validProof(id) && wire.assetPattern.test(currency));
    return { id, kind: "", currency };
  }
  requireShape(validObjectId(key));
  return { id: key, kind: "", currency: "" };
}
export function keyOf(command: Registration) {
  switch (command.page) {
    case "dictionaries":
      return dictionaryKey(command.input);
    case "accounts":
      return ledgerKey(command.row);
    case "externals":
      return command.input.id;
  }
}
export function whole(access: Access) {
  const list = access.profile.grants;
  return list.includes("OPS_ALL_ACCOUNTS") && list.includes("OPS_ALL_PARTIES");
}
export function directoryScope(access: Access, page: Directory | "recipients") {
  if (page === "externals" || page === "dictionaries") return whole(access);
  const customers =
    access.profile.grants.includes("OPS_ALL_PARTIES") ||
    access.profile.accounts.some((row) => !row.internal);
  return customers && (page === "recipients" || access.profile.grants.includes("OPS_ALL_ACCOUNTS"));
}
export function partyAllowed(access: Access, party: string) {
  return (
    access.profile.grants.includes("OPS_ALL_PARTIES") ||
    access.profile.accounts.some((row) => !row.internal && row.id === party)
  );
}
export function sameDimensions(row: wire.Dimensions, input: wire.Dimensions) {
  return (
    row.owner === input.owner &&
    row.role === input.role &&
    row.subaccount === input.subaccount &&
    row.currency === input.currency
  );
}
export function validDimensions(access: Access, input: wire.Dimensions) {
  const { role, owner, subaccount, currency } = input;
  if (!access.profile.grants.includes("OPS_ALL_ACCOUNTS") || !wire.assetPattern.test(currency))
    return false;
  if (role === "CLIENT")
    return (
      wire.codePattern.test(owner) &&
      partyAllowed(access, owner) &&
      ["SETTLEMENT", "UNALLOCATED"].includes(subaccount)
    );
  return (
    whole(access) &&
    ["TRADING", "FEE", "EQUITY"].includes(role) &&
    owner === access.profile.organization &&
    validProof(subaccount) &&
    !/\d{8}/.test(subaccount)
  );
}
export function validDictionary(kind: Kind, code: string, entity: string, channelType?: string) {
  if (!wire.codePattern.test(code)) return false;
  switch (kind) {
    case "ENTITY":
      return code === entity;
    case "CURRENCY":
      return wire.assetPattern.test(code);
    case "CHANNEL":
      return (
        channelType === "BANK" ||
        (channelType === "CHAIN" && ["BITCOIN", "ETHEREUM"].includes(code))
      );
    case "VENUE":
      return true;
  }
}
export function zeroBalance(value: string) {
  return /^0(?:\.0+)?$/.test(value);
}
export function validBank(row: wire.Bank) {
  return (
    wire.safeRegistryText(row.holder) &&
    wire.safeRegistryText(row.bankName) &&
    /^[A-Z]{2}$/.test(row.region) &&
    wire.numberPattern.test(row.number) &&
    /[1-9]/.test(row.number)
  );
}
export function validAlias(value: string, banking = false) {
  return (
    wire.codePattern.test(value) &&
    !/\d{8}/.test(value) &&
    (!banking || wire.safeRegistryText(value))
  );
}
export function validReference(value: string) {
  return validProof(value) && !wire.numberPattern.test(value);
}
export function validObjectId(value: string) {
  return validID(value) && !wire.numberPattern.test(value);
}

type Filter = Record<string, string>;
function checkPage<T extends { status: string; updatedAt: string }>(
  data: { entity: string; items: readonly T[] },
  entity: string,
  filter: Filter,
  id: (row: T) => string,
) {
  requireShape(data.entity === entity);
  distinct(data.items.map(id));
  for (const row of data.items) requireShape(!filter.status || row.status === filter.status);
}
export function checkCodes(
  page: ReturnType<typeof wire.dictionaries>,
  entity: string,
  filter: Filter,
) {
  checkPage(page, entity, filter, dictionaryKey);
  for (const row of page.items) {
    requireShape(
      (!filter.kind || row.kind === filter.kind) && (!filter.id || row.code === filter.id),
    );
    requireShape(
      (row.kind === "CHANNEL") === (row.channelType !== undefined) &&
        validDictionary(row.kind, row.code, entity, row.channelType),
    );
  }
}
export function checkCategory(account: wire.Preview | wire.Ledger) {
  const expected = account.role.startsWith("BROKER_") ? "BROKER" : account.role;
  requireShape(expected === account.category);
}
export function checkAccounts(
  page: ReturnType<typeof wire.accounts>,
  entity: string,
  filter: Filter,
) {
  checkPage(page, entity, filter, ledgerKey);
  for (const row of page.items) {
    checkCategory(row);
    requireShape(!filter.kind || row.role === filter.kind);
    requireShape(!filter.id || row.ledgerKey === filter.id);
    requireShape(!filter.currency || row.currency === filter.currency);
  }
}
export function checkExternals(
  page: ReturnType<typeof wire.externals>,
  entity: string,
  filter: Filter,
) {
  checkPage(page, entity, filter, (row) => row.id);
  for (const row of page.items) {
    requireShape(!filter.id || row.id === filter.id);
    requireShape(!filter.kind || row.kind === filter.kind);
    if (filter.search) {
      const phrase = filter.search.toLowerCase();
      requireShape(
        row.id.toLowerCase().includes(phrase) || row.name.toLowerCase().includes(phrase),
      );
    }
    requireShape(
      (row.kind === "BANK") === !!row.bank &&
        row.accounts.length > 0 &&
        validAlias(row.accountAlias, row.kind === "BANK"),
    );
    distinct(row.accounts.map(ledgerKey));
    const expected = {
      CEX: ["VENUE"],
      BANK: ["BANK"],
      BROKER: ["BROKER_MARGIN", "BROKER_POSITION"],
    }[row.kind];
    const byAsset = new Map<string, Set<string>>();
    for (const account of row.accounts) {
      checkCategory(account);
      requireShape(
        account.externalId === row.id &&
          account.status === row.status &&
          account.owner === row.provider,
      );
      requireShape(expected.includes(account.role));
      const suffix = row.kind === "BROKER" ? `.${account.role.slice(7).toLowerCase()}` : "";
      requireShape(row.accountAlias + suffix === account.subaccount);
      if (row.kind === "BANK") requireShape(fiat.has(account.currency));
      const set = byAsset.get(account.currency) ?? new Set();
      requireShape(!set.has(account.role));
      set.add(account.role);
      byAsset.set(account.currency, set);
    }
    for (const roles of byAsset.values()) requireShape(roles.size === expected.length);
  }
}

export function registration(access: Access, operationId: string, cmd: Registration) {
  const { page, input } = cmd;
  const payload = { ...input, operationId };
  const create = input.action === "CREATE";
  requireShape((input.expectedVersion === "0") === create && validReference(input.proof));
  let grant: string = grants[page],
    path = `/${page}`;
  switch (cmd.page) {
    case "dictionaries": {
      const row = wire.dictionaryChange(payload);
      requireShape(whole(access));
      requireShape((row.action !== "DISABLE") === (row.name !== undefined));
      requireShape((create && row.kind === "CHANNEL") === (row.channelType !== undefined));
      if (create)
        requireShape(
          validDictionary(row.kind, row.code, access.profile.organization, row.channelType),
        );
      break;
    }
    case "accounts": {
      const row = wire.accountChange(payload);
      requireShape(validDimensions(access, row) && sameDimensions(cmd.row, row));
      checkCategory(cmd.row);
      requireShape(
        (create
          ? cmd.row.status === ""
          : cmd.row.status === "ACTIVE" && cmd.row.version === row.expectedVersion) &&
          zeroBalance(cmd.row.balance),
      );
      break;
    }
    case "externals": {
      const current = cmd.row;
      requireShape(validObjectId(cmd.input.id));
      if (cmd.input.action === "CREATE") {
        const row = wire.externalCreate(payload);
        requireShape(
          whole(access) &&
            validAlias(row.accountAlias, row.kind === "BANK") &&
            row.assets.length > 0 &&
            row.assets.length <= 32,
        );
        distinct(row.assets);
        requireShape((row.kind === "BANK") === !!row.bank);
        if (row.bank) requireShape(row.assets.every((asset) => fiat.has(asset)));
      } else {
        requireShape(
          !!current &&
            current.id === cmd.input.id &&
            current.status === "ACTIVE" &&
            current.version === input.expectedVersion,
        );
        if (cmd.input.action === "DISABLE") {
          wire.disable(payload);
          requireShape(
            whole(access) && current.accounts.every((account) => zeroBalance(account.balance)),
          );
        } else {
          wire.externalReveal(payload);
          requireShape(whole(access) && !!current.bank);
          grant = "BANK_REVEAL";
          path = "/bank-reveals";
        }
      }
      break;
    }
  }
  return { page, path, read: "REGISTRY_READ", grant, body: JSON.stringify(payload) };
}
export function verifyRegistration(body: string, page: Directory, command?: Registration) {
  const reveal = command?.input.action === "REVEAL";
  const result = reveal
    ? read(wire.revealed, body)
    : { receipt: read(wire.applied, body), disclosure: undefined };
  const { receipt, disclosure } = result,
    row = receipt.audit;
  const bank = row.kind === "BANK_REVEAL";
  requireShape(row.section === page && (bank ? page === "externals" : row.kind === grants[page]));
  registryLocation(page, row.resourceId);
  if (command) {
    requireShape(command.page === page && row.resourceId === keyOf(command) && bank === reveal);
    const revision = BigInt(command.input.expectedVersion);
    requireShape(BigInt(row.version) === (bank ? revision : revision + 1n));
  }
  if (disclosure) {
    requireShape(
      command?.page === "externals" &&
        disclosure.revealId === receipt.operationId &&
        disclosure.number.slice(-4) === command.row?.bank?.last4,
    );
    requireShape(disclosure.expiresAt > row.effectiveAt);
  }
  return { ...receipt, disclosure };
}
