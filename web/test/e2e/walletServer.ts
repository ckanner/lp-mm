import type { BrowserContext, Request, Route } from "@playwright/test";
import { checkKyc } from "../../packages/contracts/src/kyc";
import {
  decodeWallet,
  encodeWallet,
  kycFields,
  type ProblemCode,
  problemStatus,
  WalletProblemSchema,
  WalletSessionSchema,
} from "../../packages/contracts/src/wallet";
import {
  type CallName,
  calls,
  history,
  type Input,
  type Limit,
  type Output,
  type Purpose,
  type Session,
  upload,
} from "../../packages/wallet/src/api";
import { fundsServer } from "../../packages/wallet/test/funds";
import { digestOf } from "../../packages/wallet/test/history";

export const origin = "http://127.0.0.1:4178";
export const customer = "customer@example.test";
export const password = "correct horse";
export const totp = {
  secret: "JBSWY3DPEHPK3PXP",
  otpauthUri: "otpauth://totp/Octoport:customer?secret=JBSWY3DPEHPK3PXP&issuer=Octoport",
};

const at = (seconds: number) => new Date(Date.now() + seconds * 1000).toISOString();
// The site answers with its own clock, like every HTTP server.
const headers = () => ({ "Content-Type": "application/json", Date: new Date().toUTCString() });
/** What goes with an export. The digest is that of the whole file, whatever is sent. */
export const csvHeaders = async (file: string) => ({
  ...headers(),
  "Content-Type": "text/csv; charset=utf-8",
  "Content-Digest": await digestOf(file),
});
const csrfOf = (n: number) => String(n).padStart(43, "A");

export class Refusal extends Error {
  readonly code: ProblemCode;
  readonly retryAt: string | undefined;
  readonly fields: string[];
  readonly limit: Limit | undefined;
  constructor(code: ProblemCode, seconds?: number, fields: string[] = [], limit?: Limit) {
    super(code);
    this.limit = limit;
    this.fields = fields;
    this.code = code;
    this.retryAt = seconds === undefined ? undefined : at(seconds);
  }
}

/** The names in the path of a route, or nothing when it is another route. */
const pathOf = (route: string, name: string) =>
  new RegExp(`^${route.replace(/:(\w+)/g, "(?<$1>[^/]+)")}$`).exec(name);
type Handlers = { [N in CallName]: (input: Input<N>) => Output<N> };

/**
 * One customer in memory, behind the generated contract. Both bodies pass the
 * contract codec, so a request or reply outside of it fails the test. It lives
 * in the test directory only and never reaches a build.
 */
export class WalletServer {
  /** Everything the page has sent, in order. */
  readonly requests: string[] = [];
  readonly outside: string[] = [];
  /** Answers once instead of the customer record. */
  readonly next = new Map<CallName, (input: unknown) => "drop" | undefined>();
  /** Balances, instructions and payout methods, by the rules that the unit tests use. */
  readonly bank = fundsServer(
    (code, until, limit) =>
      new Refusal(code, until ? (Date.parse(until) - Date.now()) / 1000 : undefined, [], limit),
  );
  /** The letters by page. */
  readonly letters = new Map<string, string>();
  account = {
    uid: "U0001",
    email: customer,
    password,
    emailVerified: true,
    fund: undefined as string | undefined,
    totp: false,
    revision: 1,
  };
  /** The application, with synthetic answers only. */
  kyc = {
    status: "ACTIVE",
    stages: [] as Output<"readKyc">["stages"],
    reason: undefined as string | undefined,
    draft: undefined as Output<"readKycDraft"> | undefined,
    /** The version that the draft was saved for. Reading it tells the one of today. */
    savedFor: kycFields.version,
    submissions: [] as Input<"submitKyc">[],
    /** What the scanner says of a new document. */
    scan: "CLEAN",
    /** Whether a refused application may come back, and bank accounts be opened. */
    again: false,
    banking: false,
  };
  /** Answers the next upload instead of storing it. */
  storing: (() => Promise<void> | void) | undefined;
  /** Answers the next export instead of the whole file. */
  exporting: ((route: Route, file: string) => Promise<void>) | undefined;
  readonly stored: Purpose[] = [];
  resend = 60;
  private signedIn = false;
  private scope = "FULL";
  private csrf = 1;
  private change: Output<"changeEmail"> | undefined;
  private recovery: Output<"startRecovery"> | undefined;
  private count = 0;

  private session(): Session {
    const { uid, email, emailVerified, fund, totp, revision } = this.account;
    return {
      uid,
      email,
      emailVerified,
      locale: "zh-CN",
      csrf: csrfOf(this.csrf),
      expiresAt: at(600),
      identityRevision: String(revision),
      fundPasswordSet: fund !== undefined,
      totpEnabled: totp,
      kycStatus: this.kyc.status,
      registeredAt: "2026-12-01T02:00:00.000Z",
      ...(revision > 1 ? { cooldownUntil: at(86400) } : {}),
      scope: this.scope,
    };
  }
  /** What a security change does to the session that asked for it. */
  private renew() {
    this.csrf++;
    this.account.revision++;
    return this.session();
  }
  private letter(page: string) {
    this.letters.set(page, `${page.replace(/\W/g, "")}${++this.count}`.padEnd(43, "x"));
    return { resendAt: at(this.resend) };
  }
  private open(page: string, token: string) {
    if (this.letters.get(page) !== token) throw new Refusal("TOKEN_INVALID");
    this.letters.delete(page);
  }
  private prove(given: string, otp: string | undefined) {
    if (given !== this.account.password) throw new Refusal("INVALID_CREDENTIALS");
    if (this.account.totp && !otp) throw new Refusal("OTP_REQUIRED");
    if (this.account.totp && otp !== "123456") throw new Refusal("OTP_INVALID");
  }
  signIn() {
    this.signedIn = true;
    this.scope = "FULL";
    this.csrf++;
    return this.session();
  }
  signOut() {
    this.signedIn = false;
  }

  private progress(): Output<"readKyc"> {
    const { status, stages, reason, submissions } = this.kyc;
    return {
      applicationId: "A1",
      version: submissions.length,
      applicantType: this.kyc.draft?.applicantType ?? "INDIVIDUAL",
      status,
      stages,
      canResubmit: this.kyc.again,
      bankingOpen: this.kyc.banking,
      ...(reason ? { rejectionReason: reason } : {}),
      ...(submissions.length ? { submittedAt: "2026-12-24T01:00:00.000Z" } : {}),
    };
  }
  private draft() {
    if (!this.kyc.draft) throw new Refusal("NOT_FOUND");
    return this.kyc.draft;
  }
  /** The decision of a stage, made elsewhere. */
  decide(status: string, stages: [string, string][], reason?: string, again = false) {
    const decidedAt = "2026-12-24T02:00:00.000Z";
    Object.assign(this.kyc, {
      status,
      reason,
      again,
      stages: stages.map(([stage, status]) => ({
        stage,
        status,
        ...(["APPROVED", "REJECTED"].includes(status) ? { decidedAt } : {}),
      })),
    });
  }
  private readonly handlers: Handlers = {
    register: ({ email, password }) => {
      Object.assign(this.account, { email, password, emailVerified: false });
      return this.letter("verify-email");
    },
    signIn: ({ email, password, otp, recovery }) => {
      if (email !== this.account.email) throw new Refusal("INVALID_CREDENTIALS");
      this.prove(password, recovery ? "123456" : otp);
      this.signIn();
      if (recovery) this.scope = "RECOVERY";
      return this.session();
    },
    sendVerification: () => this.letter("verify-email"),
    verifyEmail: ({ token }) => {
      this.open("verify-email", token);
      this.account.emailVerified = true;
      return {};
    },
    forgotPassword: () => this.letter("reset-password"),
    resetPassword: ({ token, newPassword }) => {
      this.open("reset-password", token);
      this.account.password = newPassword;
      this.signOut();
      return {};
    },
    changePassword: ({ currentPassword, newPassword, otp }) => {
      this.prove(currentPassword, otp);
      this.account.password = newPassword;
      this.signOut();
      return {};
    },
    changeEmail: ({ password, newEmail, otp }) => {
      this.prove(password, otp);
      this.letter("change-email");
      this.change = {
        changeId: "C1",
        newEmail,
        oldRequired: this.account.emailVerified,
        oldConfirmed: false,
        newConfirmed: false,
        status: "PENDING",
        expiresAt: at(1800),
        resendAt: at(this.resend),
      };
      return this.change;
    },
    readEmailChange: () => {
      if (!this.change) throw new Refusal("NOT_FOUND");
      return this.change;
    },
    cancelEmailChange: () => {
      if (!this.change) throw new Refusal("NOT_FOUND");
      this.change = { ...this.change, status: "CANCELLED" };
      return this.change;
    },
    confirmEmailChange: ({ token }) => {
      this.open("change-email", token);
      if (!this.change) throw new Refusal("TOKEN_INVALID");
      if (!this.change.oldConfirmed) {
        this.letter("change-email");
        this.change = { ...this.change, oldConfirmed: true };
      } else {
        this.change = { ...this.change, newConfirmed: true, status: "COMPLETED" };
        this.account.email = this.change.newEmail;
        this.signOut();
      }
      return this.change;
    },
    setFundPassword: ({ loginPassword, currentFundPassword, newFundPassword, otp }) => {
      this.prove(loginPassword, otp);
      if (this.account.fund !== currentFundPassword) throw new Refusal("FUND_PASSWORD_INVALID");
      this.account.fund = newFundPassword;
      return this.renew();
    },
    enrollTotp: ({ loginPassword, currentOtp }) => {
      this.prove(loginPassword, currentOtp);
      return { enrollmentId: "E1", ...totp, expiresAt: at(600) };
    },
    confirmTotp: ({ otp }) => {
      if (otp !== "123456") throw new Refusal("OTP_INVALID");
      this.account.totp = true;
      return this.renew();
    },
    sendRecoveryMail: () => this.letter("recovery"),
    startRecovery: ({ kind, loginPassword, mailToken }) => {
      if (loginPassword !== this.account.password) throw new Refusal("INVALID_CREDENTIALS");
      this.open("recovery", mailToken);
      this.recovery = { recoveryId: "R1", kind, status: "PENDING_REVIEW", submittedAt: at(0) };
      return this.recovery;
    },
    readRecovery: () => {
      if (!this.recovery) throw new Refusal("NOT_FOUND");
      return this.recovery;
    },
    readKyc: () => this.progress(),
    readKycDraft: () => this.draft(),
    saveKycDraft: ({ baseRevision, ...content }) => {
      const { draft } = this.kyc;
      if (content.schemaVersion !== kycFields.version || baseRevision !== (draft?.revision ?? "0"))
        throw new Refusal("KYC_STALE");
      this.kyc.savedFor = content.schemaVersion;
      this.kyc.draft = {
        applicationId: "A1",
        attachments: draft?.attachments ?? [],
        ...content,
        revision: String(Number(baseRevision) + 1),
        savedAt: at(0),
      };
      return this.kyc.draft;
    },
    submitKyc: (input) => {
      const { revision, attachments, schemaVersion, ...form } = this.draft();
      if (input.revision !== revision || this.kyc.savedFor !== schemaVersion)
        throw new Refusal("KYC_STALE");
      const documents = attachments.map(({ slot, ownerId }) =>
        ownerId ? { slot, ownerId } : { slot },
      );
      const named = (status: string) =>
        attachments
          .filter((row) => row.scanStatus === status)
          .map(({ slot, ownerId }) => `${ownerId ? `owners.${ownerId}.` : ""}attachments.${slot}`);
      const today = new Date().toISOString().slice(0, 10);
      const wrong = [...checkKyc({ ...form, documents }, today), ...named("REJECTED")];
      if (wrong.length) throw new Refusal("KYC_INCOMPLETE", undefined, wrong);
      const waiting = named("QUARANTINED");
      if (waiting.length) throw new Refusal("ATTACHMENT_PENDING", undefined, waiting);
      this.kyc.submissions.push(input);
      this.decide("PENDING_INTERNAL", [["INTERNAL", "IN_PROGRESS"]]);
      return this.progress();
    },
    deleteAttachment: ({ attachmentId }) => {
      const draft = this.draft();
      const attachments = draft.attachments.filter((row) => row.attachmentId !== attachmentId);
      this.kyc.draft = { ...draft, attachments };
      return {};
    },
    ...this.bank.handlers,
    sendBeneficiaryMail: (target) => {
      const { resendAt } = this.bank.handlers.sendBeneficiaryMail(target);
      this.letters.set("recipients", this.bank.funds.token);
      return { resendAt };
    },
  };

  /** The body is the file. Everything else is in the address. */
  private async store(route: Route, request: Request, attachmentId: string) {
    const { searchParams } = new URL(request.url());
    const purpose = { attachmentId, ...Object.fromEntries(searchParams) } as Purpose;
    encodeWallet(upload.input, purpose);
    const type = request.headers()["content-type"] ?? "";
    if (!(kycFields.upload.mediaTypes as readonly string[]).includes(type))
      throw new Refusal("ATTACHMENT_INVALID");
    const { storing } = this;
    this.storing = undefined;
    await storing?.();
    const draft = this.draft();
    const { slot, ownerId = "" } = purpose;
    if (ownerId && !draft.owners.some((owner) => owner.ownerId === ownerId))
      throw new Refusal("NOT_FOUND");
    const paper = {
      attachmentId,
      slot,
      ownerId,
      mediaType: type,
      size: 2048,
      sha256: "a".repeat(64),
      scanStatus: this.kyc.scan,
      uploadedAt: at(0),
    };
    const others = draft.attachments.filter((row) => row.slot !== slot || row.ownerId !== ownerId);
    this.kyc.draft = { ...draft, attachments: [...others, paper] };
    this.stored.push(purpose);
    return route.fulfill({ headers: headers(), body: encodeWallet(upload.output, paper) });
  }

  private guard(request: Request, route: string) {
    const open = [calls.register, calls.signIn, calls.forgotPassword, calls.resetPassword];
    if (open.some((call) => call.route === route)) return;
    if (!this.signedIn) throw new Refusal("UNAUTHENTICATED");
    const csrf = request.headers()["x-csrf-token"];
    // Reading the session is how a page learns the token in the first place.
    if (csrf === undefined && route === "GET /wallet/v1/session") return;
    if (csrf !== csrfOf(this.csrf)) throw new Refusal("FORBIDDEN");
  }

  private async answer(route: Route, request: Request, name: string) {
    this.guard(request, name);
    if (name === "GET /wallet/v1/session")
      return route.fulfill({
        headers: headers(),
        body: encodeWallet(WalletSessionSchema, this.session()),
      });
    if (name === "POST /wallet/v1/session/logout") {
      this.signOut();
      return route.fulfill({ status: 204 });
    }
    const place = /^(\w+) \/wallet\/v1\/kyc\/attachments\/([\w-]+)$/.exec(name);
    if (place?.[1] === "PUT") return this.store(route, request, place[2] ?? "");
    if (name === history.route) {
      const asked = Object.fromEntries(new URL(request.url()).searchParams);
      const file = this.bank.history(decodeWallet(history.input, JSON.stringify(asked)));
      const { exporting } = this;
      this.exporting = undefined;
      if (exporting) return exporting(route, file);
      return route.fulfill({ headers: await csvHeaders(file), body: file });
    }
    const found = Object.entries(calls).find(([, call]) => pathOf(call.route, name));
    if (!found) throw new Error(`unexpected ${name}`);
    const [key, call] = found as [CallName, (typeof calls)[CallName]];
    const body = request.postData();
    const { searchParams } = new URL(request.url());
    const path = { ...pathOf(call.route, name)?.groups, ...Object.fromEntries(searchParams) };
    const input = decodeWallet(call.input, body ?? JSON.stringify(path));
    const once = this.next.get(key);
    this.next.delete(key);
    if (once?.(input) === "drop") return route.abort("connectionreset");
    const handler = this.handlers[key] as (input: unknown) => unknown;
    const output = handler(input);
    if (call.output.name === "Nothing") return route.fulfill({ status: 204 });
    return route.fulfill({
      headers: headers(),
      body: encodeWallet(call.output, output as never),
    });
  }

  async attach(context: BrowserContext) {
    await context.route("**/*", async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== origin) {
        this.outside.push(request.url());
        return route.abort();
      }
      if (!["fetch", "xhr"].includes(request.resourceType())) return route.continue();
      const name = `${request.method()} ${url.pathname}`;
      this.requests.push(name);
      try {
        await this.answer(route, request, name);
      } catch (error) {
        if (!(error instanceof Refusal)) {
          this.outside.push(String(error));
          return route.abort();
        }
        const { code, retryAt, fields, limit } = error;
        await route.fulfill({
          status: problemStatus(code),
          headers: headers(),
          body: encodeWallet(WalletProblemSchema, {
            code,
            requestId: "R1",
            fields,
            ...(retryAt ? { retryAt } : {}),
            ...(limit ? { limitAmount: limit.amount, limitCurrency: limit.currency } : {}),
          }),
        });
      }
    });
  }

  link(page: string) {
    const token = this.letters.get(page);
    if (!token) throw new Error(`no letter for ${page}`);
    return `${origin}/app#/${page}?token=${token}`;
  }
  sent(name: CallName) {
    return this.requests.filter((request) => pathOf(calls[name].route, request)).length;
  }
}
