import {
  decodeWallet,
  messageBytes,
  type ProblemCode,
  problemStatus,
  WalletProblemSchema,
  type WalletRoute,
  WalletSessionSchema,
} from "@lpmm/contracts/wallet";
import { bounded } from "@lpmm/session/reply";
import { type Gateway, type Session, WalletFailure } from "./session";

type Fixed<R> = R extends `${string}:${string}` ? never : R;
type Options = Readonly<{ signal: AbortSignal; body?: string; session?: Session | undefined }>;

/** Sends one request, once. Resolves to the JSON text of a successful reply. */
export async function send(route: Fixed<WalletRoute>, options: Options): Promise<string> {
  const { signal, body, session } = options;
  const [method, path] = route.split(" ") as [string, string];
  const response = await fetch(path, {
    method,
    headers: {
      Accept: "application/json",
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      // Another tab can replace the shared cookie. Bind the request to the
      // session this view belongs to.
      ...(session ? { "X-CSRF-Token": session.csrf } : {}),
    },
    ...(body === undefined ? {} : { body }),
    cache: "no-store",
    credentials: "same-origin",
    mode: "same-origin",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal: AbortSignal.any([signal, AbortSignal.timeout(10000)]),
  });
  if (response.status === 204) return "";
  const reply = await bounded(response, messageBytes(WalletSessionSchema));
  if (reply.type !== "application/json") throw new TypeError("unexpected reply type");
  if (response.status === 200) return reply.body;
  const code = decodeWallet(WalletProblemSchema, reply.body).code as ProblemCode;
  if (problemStatus(code) !== response.status) throw new TypeError("unexpected reply status");
  throw new WalletFailure(code);
}

export const gateway: Gateway = {
  async read(signal, session) {
    try {
      return decodeWallet(
        WalletSessionSchema,
        await send("GET /wallet/v1/session", { signal, session }),
      );
    } catch (error) {
      if (error instanceof WalletFailure && error.code === "UNAUTHENTICATED") return null;
      throw error;
    }
  },
  async signOut(signal, session) {
    await send("POST /wallet/v1/session/logout", { signal, session, body: "{}" });
  },
};
