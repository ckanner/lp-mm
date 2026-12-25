import {
  type Currency,
  decodeWallet,
  encodeWallet,
  type Locale,
  messageBytes,
  NothingSchema,
  type ProblemCode,
  problemStatus,
  queries,
  WalletProblemSchema,
  type WalletRoute,
  WalletSessionSchema,
  walletValues,
} from "@lpmm/contracts/wallet";
import { bounded } from "@lpmm/session/reply";
import { clockStart } from "@lpmm/ui/Clock";
import {
  type CallName,
  calls,
  type Gateway,
  history,
  type Input,
  type Output,
  type Session,
  upload,
  WalletFailure,
} from "./api";
import { isTable } from "./history";

type Options = Readonly<{
  signal?: AbortSignal | undefined;
  body?: string | File | undefined;
  session?: Session | undefined;
  /** Fills the parameters of the path, and those that the contract puts behind it. */
  params?: Readonly<Record<string, unknown>> | undefined;
  /** The largest reply. */
  most?: number | undefined;
  /** What a successful reply is, when it is not a message. */
  type?: "text/csv";
}>;

// A file may take as long as the site waits for it, and a little more.
const patience = { json: 10000, file: 35000 };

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

/** From when a document may be sent again, which the server says in seconds. */
function resumesAt(response: Response): string | undefined {
  const seconds = response.headers.get("retry-after") ?? "";
  if (response.status !== 503 || !/^[1-9]\d{0,4}$/.test(seconds)) return undefined;
  return new Date(gateway.now() + Number(seconds) * 1000).toISOString();
}

/** RFC 9530, over the very bytes that were read: strict UTF-8 has only one way to write them. */
async function digestOf(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return `sha-256=:${btoa(String.fromCharCode(...new Uint8Array(digest)))}:`;
}

/** Sends one request, once. Resolves to the text of a successful reply. */
export async function send(route: WalletRoute, options: Options): Promise<string> {
  const { signal, body, session, params = {}, type } = options;
  const [method, path] = route.split(" ") as [string, string];
  const target = path.replace(/:(\w+)/g, (_, name) => encodeURIComponent(`${params[name]}`));
  const asked = (queries as Partial<Record<WalletRoute, readonly string[]>>)[route] ?? [];
  const given = asked.flatMap((name) => (params[name] ? [[name, `${params[name]}`]] : []));
  const query = given.length ? `?${new URLSearchParams(given)}` : "";
  const file = body instanceof File;
  const deadline = AbortSignal.timeout(file || type ? patience.file : patience.json);
  const response = await fetch(target + query, {
    method,
    headers: {
      Accept: type ? `${type}, application/json` : "application/json",
      ...(body === undefined ? {} : { "Content-Type": file ? body.type : "application/json" }),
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
  const resumes = resumesAt(response);
  // The site refuses a document without reading it, and has no body to say so.
  if (file && resumes && !response.headers.has("content-type"))
    throw new WalletFailure("UNAVAILABLE", resumes);
  const reply = await bounded(response, options.most ?? messageBytes(WalletSessionSchema));
  const done = response.status === 200;
  // A refusal is always a message.
  if (reply.type !== ((done && type) || "application/json"))
    throw new TypeError("unexpected reply type");
  // What was cut off on the way, or changed, must not pass for a whole file.
  if (done && type && response.headers.get("content-digest") !== (await digestOf(reply.body)))
    throw new TypeError("broken file");
  if (done) return reply.body;
  const problem = decodeWallet(WalletProblemSchema, reply.body);
  const code = problem.code as ProblemCode;
  if (problemStatus(code) !== response.status) throw new TypeError("unexpected reply status");
  const { retryAt = resumes, limitAmount: amount, limitCurrency: currency } = problem;
  const limit = amount && currency ? { amount, currency: currency as Currency } : undefined;
  throw new WalletFailure(code, retryAt, problem.fields, limit);
}

/** Writes a message, or refuses it on this side, so that it is certainly not sent. */
function written(...message: Parameters<typeof encodeWallet>): string {
  try {
    return encodeWallet(...message);
  } catch {
    throw new WalletFailure("INVALID_REQUEST");
  }
}

async function call<N extends CallName>(name: N, input: Input<N>, session?: Session) {
  const { route, input: request, output } = calls[name];
  const message = written(request, input);
  const body = /^(?:GET|DELETE) /.test(route) ? undefined : message;
  const reply = await send(route, { body, session, params: input, most: messageBytes(output) });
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
  async upload(purpose, file, session, signal) {
    written(upload.input, purpose);
    const reply = await send(upload.route, { signal, body: file, session, params: purpose });
    return decodeWallet(upload.output, reply);
  },
  async history(request, session, signal) {
    written(history.input, request);
    const most = walletValues.transactionExport.bytes;
    const options = { signal, session, params: request, most, type: "text/csv" } as const;
    const text = await send(history.route, options);
    if (!isTable(text, request.locale as Locale)) throw new TypeError("unexpected table");
    return text;
  },
};
