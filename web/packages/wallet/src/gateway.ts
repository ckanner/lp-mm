import {
  decodeWallet,
  encodeWallet,
  messageBytes,
  NothingSchema,
  type ProblemCode,
  problemStatus,
  WalletProblemSchema,
  WalletSessionSchema,
} from "@lpmm/contracts/wallet";
import { bounded } from "@lpmm/session/reply";
import { clockStart } from "@lpmm/ui/Clock";
import {
  type CallName,
  calls,
  type Fixed,
  type Gateway,
  type Input,
  type Output,
  type Session,
  WalletFailure,
} from "./api";

type Options = Readonly<{
  signal?: AbortSignal | undefined;
  body?: string | undefined;
  session?: Session | undefined;
}>;

// The server's clock as of the last reply. This device only measures how much
// time has passed since then, so its own setting never matters. The time is that
// of the site, which does not pass on the one of the service behind it.
let server = Date.now();
let since = clockStart();

function calibrate(response: Response) {
  const date = Date.parse(response.headers.get("date") ?? "");
  if (Number.isNaN(date)) return;
  server = date;
  since = clockStart();
}

/** Sends one request, once. Resolves to the JSON text of a successful reply. */
export async function send(route: Fixed, options: Options): Promise<string> {
  const { signal, body, session } = options;
  const [method, path] = route.split(" ") as [string, string];
  const deadline = AbortSignal.timeout(10000);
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
    signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
  });
  calibrate(response);
  if (response.status === 204) return "";
  const reply = await bounded(response, messageBytes(WalletSessionSchema));
  if (reply.type !== "application/json") throw new TypeError("unexpected reply type");
  if (response.status === 200) return reply.body;
  const problem = decodeWallet(WalletProblemSchema, reply.body);
  const code = problem.code as ProblemCode;
  if (problemStatus(code) !== response.status) throw new TypeError("unexpected reply status");
  throw new WalletFailure(code, problem.retryAt);
}

async function call<N extends CallName>(name: N, input: Input<N>, session?: Session) {
  const { route, input: request, output } = calls[name];
  let body: string | undefined;
  if (!/^(?:GET|DELETE) /.test(route)) {
    try {
      body = encodeWallet(request, input);
    } catch {
      // Refused by the contract on this side, so certainly not sent.
      throw new WalletFailure("INVALID_REQUEST");
    }
  }
  const reply = await send(route, { body, session });
  if ((reply === "") !== (output === NothingSchema)) throw new TypeError("unexpected reply body");
  return (reply === "" ? {} : decodeWallet(output, reply)) as Output<N>;
}

export const gateway: Gateway = {
  now: () => server + Math.max(performance.now() - since.tick, Date.now() - since.wall, 0),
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
  call,
};
