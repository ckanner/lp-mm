import { createHmac } from "node:crypto";
import { closeSync, constants, fstatSync, openSync, readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";

// The trial build observes USDT/USD at 0.9999 to 1.0001. A purchase of
// 3503.5 USDT holds its cost at the ask, rounded up to the cent. The amount
// payable stays in USDT. TestConnected seeds an even rate and holds 3503.5.
export const held = { used: "3503.86", available: "196496.14", shown: "3,503.86" };

export const roles = ["customer", "platform-reader", "dealer", "operator", "ops-reader"] as const;
export type Role = (typeof roles)[number];
type Login = { username: string; password: string; secret: string };
export type Fixture = {
  users: Record<Role, Login>;
  party: string;
  internalAccount: string;
  pair: string;
  quantity: string;
};
function check(condition: boolean): asserts condition {
  if (!condition) throw new Error("本次隔离联调的身份或样例无效");
}
export function loadFixture(account?: "second"): Fixture {
  const path = process.env.LPMM_CONNECTED_FIXTURE;
  check(!!path);
  const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const stat = fstatSync(fd);
    check(
      stat.isFile() &&
        stat.nlink === 1 &&
        (stat.mode & 0o777) === 0o600 &&
        stat.uid === process.getuid?.() &&
        stat.size > 0 &&
        stat.size <= 65536,
    );
    const parsed: Fixture & { users: { second?: Login } } = JSON.parse(readFileSync(fd, "utf8"));
    check(
      parsed.party === "client" &&
        parsed.internalAccount === "internal" &&
        parsed.pair === "BTC/USDT" &&
        parsed.quantity === "0.05",
    );
    if (account) {
      // The second party has its own real customer role. Verify its
      // one-use credentials through the same checks as the first one.
      const other = parsed.users[account];
      check(
        other?.username === "buyer-second" && other.username !== parsed.users.customer.username,
      );
      parsed.users.customer = other;
      parsed.party = account;
    }
    for (const role of roles) {
      const { username, password, secret } = parsed.users[role];
      check(typeof username === "string" && /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(username));
      check(typeof password === "string" && !!password && Buffer.byteLength(password) <= 256);
      check(
        typeof secret === "string" &&
          Buffer.from(secret, "base64").length === 32 &&
          Buffer.from(secret, "base64").toString("base64") === secret,
      );
    }
    check(new Set(roles.map((role) => parsed.users[role].username)).size === roles.length);
    return parsed;
  } catch {
    throw new Error("只接受当前测试进程所属的 0600 一次性假身份文件");
  } finally {
    closeSync(fd);
  }
}
const spent = new Map<string, number>();
// Same moving factor and HMAC as the local test issuer. Never retain the seed
// or the six-digit value in a browser, fixture attachment or test title.
export async function nextCode(user: Login, role: Role): Promise<string> {
  let step = Math.floor(Date.now() / 30000);
  const keyId = `${role}:${user.username}`;
  const last = spent.get(keyId) ?? 0;
  if (step <= last) {
    await delay((last + 1) * 30000 - Date.now() + 100);
    step = Math.floor(Date.now() / 30000);
    check(step > last);
  }
  spent.set(keyId, step);
  const key = Buffer.from(user.secret, "base64"),
    counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const digest = createHmac("sha256", key).update(counter).digest();
  key.fill(0);
  const offset = digest.readUInt8(digest.length - 1) & 15;
  const value = digest.readUInt32BE(offset) & 0x7fffffff;
  digest.fill(0);
  return String(value % 1000000).padStart(6, "0");
}
