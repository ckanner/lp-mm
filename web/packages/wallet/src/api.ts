import {
  type Body,
  ChangeEmailRequestSchema,
  ChangePasswordRequestSchema,
  type DescMessage,
  EmailChangeSchema,
  encodeWallet,
  FundPasswordRequestSchema,
  MailAcceptedSchema,
  MailRequestSchema,
  NothingSchema,
  type ProblemCode,
  RecoveryRequestSchema,
  RecoveryStatusSchema,
  RegisterRequestSchema,
  ResetPasswordRequestSchema,
  SignInRequestSchema,
  TokenRequestSchema,
  TotpConfirmRequestSchema,
  TotpEnrollmentSchema,
  TotpEnrollRequestSchema,
  type WalletRoute,
  WalletSessionSchema,
} from "@lpmm/contracts/wallet";

export type Session = Body<typeof WalletSessionSchema>;
/** A route without a parameter in its path. */
export type Fixed<R = WalletRoute> = R extends `${string}:${string}` ? never : R;

/** A refusal the server named. Its text comes from the shared copy. */
export class WalletFailure extends Error {
  readonly code: ProblemCode;
  /** On the server's clock. Absent when waiting does not help. */
  readonly retryAt: string | undefined;
  constructor(code: ProblemCode, retryAt?: string) {
    super(code);
    this.code = code;
    this.retryAt = retryAt;
  }
}

/** Undefined when the server did not answer, or not clearly. Then a write may have worked. */
export function refusalOf(error: unknown): WalletFailure | undefined {
  return error instanceof WalletFailure && error.code !== "RESULT_UNKNOWN" ? error : undefined;
}

// Every route is checked against the generated table, and both bodies against
// the generated messages. A reply of Nothing has no body.
export const calls = {
  register: {
    route: "POST /wallet/v1/registration",
    input: RegisterRequestSchema,
    output: MailAcceptedSchema,
  },
  signIn: {
    route: "POST /wallet/v1/session/login",
    input: SignInRequestSchema,
    output: WalletSessionSchema,
  },
  sendVerification: {
    route: "POST /wallet/v1/email/verification",
    input: NothingSchema,
    output: MailAcceptedSchema,
  },
  verifyEmail: {
    route: "POST /wallet/v1/email/verify",
    input: TokenRequestSchema,
    output: NothingSchema,
  },
  forgotPassword: {
    route: "POST /wallet/v1/password/forgot",
    input: MailRequestSchema,
    output: MailAcceptedSchema,
  },
  resetPassword: {
    route: "POST /wallet/v1/password/reset",
    input: ResetPasswordRequestSchema,
    output: NothingSchema,
  },
  changePassword: {
    route: "PUT /wallet/v1/password",
    input: ChangePasswordRequestSchema,
    output: NothingSchema,
  },
  changeEmail: {
    route: "POST /wallet/v1/email/change",
    input: ChangeEmailRequestSchema,
    output: EmailChangeSchema,
  },
  readEmailChange: {
    route: "GET /wallet/v1/email/change",
    input: NothingSchema,
    output: EmailChangeSchema,
  },
  cancelEmailChange: {
    route: "DELETE /wallet/v1/email/change",
    input: NothingSchema,
    output: EmailChangeSchema,
  },
  confirmEmailChange: {
    route: "POST /wallet/v1/email/change/confirm",
    input: TokenRequestSchema,
    output: EmailChangeSchema,
  },
  setFundPassword: {
    route: "PUT /wallet/v1/fund-password",
    input: FundPasswordRequestSchema,
    output: WalletSessionSchema,
  },
  enrollTotp: {
    route: "POST /wallet/v1/totp/enrollment",
    input: TotpEnrollRequestSchema,
    output: TotpEnrollmentSchema,
  },
  confirmTotp: {
    route: "POST /wallet/v1/totp/confirm",
    input: TotpConfirmRequestSchema,
    output: WalletSessionSchema,
  },
  sendRecoveryMail: {
    route: "POST /wallet/v1/recovery/mail",
    input: NothingSchema,
    output: MailAcceptedSchema,
  },
  startRecovery: {
    route: "POST /wallet/v1/recovery",
    input: RecoveryRequestSchema,
    output: RecoveryStatusSchema,
  },
  readRecovery: {
    route: "GET /wallet/v1/recovery",
    input: NothingSchema,
    output: RecoveryStatusSchema,
  },
} as const satisfies Readonly<
  Record<string, Readonly<{ route: Fixed; input: DescMessage; output: DescMessage }>>
>;

type Table = typeof calls;
export type CallName = keyof Table;
export type Input<N extends CallName> = Body<Table[N]["input"]>;
export type Output<N extends CallName> = Body<Table[N]["output"]>;
/** Sent once. Anything but a WalletFailure leaves the outcome of a write open. */
export type Call = <N extends CallName>(
  name: N,
  input: Input<N>,
  session?: Session,
) => Promise<Output<N>>;

export type Gateway = Readonly<{
  /** The server's time in milliseconds, whatever this device believes. */
  now: () => number;
  /** Resolves to null when nobody is signed in. */
  read: (signal: AbortSignal, current?: Session) => Promise<Session | null>;
  /** Sent once. A failure leaves the outcome unknown and is never repeated. */
  signOut: (signal: AbortSignal, current: Session) => Promise<void>;
  call: Call;
}>;

// The contract alone decides what a field may hold. Ask it with a message that
// is valid in every other field.
function fits(check: () => string): boolean {
  try {
    check();
    return true;
  } catch {
    return false;
  }
}
const filler = "0".repeat(16);

export const isEmail = (email: string) => fits(() => encodeWallet(MailRequestSchema, { email }));
export const isToken = (token: string) => fits(() => encodeWallet(TokenRequestSchema, { token }));
export const isCode = (otp: string) =>
  fits(() => encodeWallet(TotpConfirmRequestSchema, { enrollmentId: "0", otp }));
export const isSecret = (newPassword: string) =>
  fits(() => encodeWallet(ResetPasswordRequestSchema, { token: filler, newPassword }));
