import {
  AssetOverviewSchema,
  AttachmentLookupSchema,
  BeneficiaryFilterSchema,
  BeneficiaryLookupSchema,
  BeneficiaryMailRequestSchema,
  BeneficiaryPageSchema,
  BeneficiaryRequestSchema,
  BeneficiarySchema,
  type Body,
  ChangeEmailRequestSchema,
  ChangePasswordRequestSchema,
  ClientBeneficiaryLookupSchema,
  ClientOrderLookupSchema,
  ClientWithdrawalLookupSchema,
  ConvertOrderSchema,
  ConvertQuoteRequestSchema,
  ConvertQuoteSchema,
  ConvertRequestSchema,
  ConvertTermsSchema,
  type Currency,
  DepositInstructionsSchema,
  type DescMessage,
  EmailChangeSchema,
  encodeWallet,
  FundPasswordRequestSchema,
  KycAttachmentSchema,
  KycDraftRequestSchema,
  KycDraftSchema,
  KycProgressSchema,
  KycSubmitRequestSchema,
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
  TransactionExportRequestSchema,
  TransactionFilterSchema,
  TransactionLookupSchema,
  TransactionPageSchema,
  TransactionSchema,
  UploadRequestSchema,
  type WalletRoute,
  WalletSessionSchema,
  WithdrawalLookupSchema,
  WithdrawalPreviewRequestSchema,
  WithdrawalPreviewSchema,
  WithdrawalRequestSchema,
  WithdrawalSchema,
} from "@lpmm/contracts/wallet";

export type Session = Body<typeof WalletSessionSchema>;
export type Limit = Readonly<{ amount: string; currency: Currency }>;
/** A refusal the server named. Its text comes from the shared copy. */
export class WalletFailure extends Error {
  readonly code: ProblemCode;
  /** On the server's clock. Absent when waiting does not help. */
  readonly retryAt: string | undefined;
  /** What to correct, by name. Never a value. */
  readonly fields: readonly string[];
  /** The limit that the amount broke, when the server names it. */
  readonly limit: Limit | undefined;
  constructor(code: ProblemCode, retryAt?: string, fields: readonly string[] = [], limit?: Limit) {
    super(code);
    this.code = code;
    this.retryAt = retryAt;
    this.fields = fields;
    this.limit = limit;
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
  readKyc: {
    route: "GET /wallet/v1/kyc",
    input: NothingSchema,
    output: KycProgressSchema,
  },
  readKycDraft: {
    route: "GET /wallet/v1/kyc/draft",
    input: NothingSchema,
    output: KycDraftSchema,
  },
  saveKycDraft: {
    route: "PUT /wallet/v1/kyc/draft",
    input: KycDraftRequestSchema,
    output: KycDraftSchema,
  },
  submitKyc: {
    route: "POST /wallet/v1/kyc/submissions",
    input: KycSubmitRequestSchema,
    output: KycProgressSchema,
  },
  deleteAttachment: {
    route: "DELETE /wallet/v1/kyc/attachments/:attachmentId",
    input: AttachmentLookupSchema,
    output: NothingSchema,
  },
  readAssets: {
    route: "GET /wallet/v1/assets",
    input: NothingSchema,
    output: AssetOverviewSchema,
  },
  readDepositInstructions: {
    route: "GET /wallet/v1/deposits/instructions",
    input: NothingSchema,
    output: DepositInstructionsSchema,
  },
  readBeneficiaries: {
    route: "GET /wallet/v1/beneficiaries",
    input: BeneficiaryFilterSchema,
    output: BeneficiaryPageSchema,
  },
  sendBeneficiaryMail: {
    route: "POST /wallet/v1/beneficiaries/mail",
    input: BeneficiaryMailRequestSchema,
    output: MailAcceptedSchema,
  },
  addBeneficiary: {
    route: "POST /wallet/v1/beneficiaries",
    input: BeneficiaryRequestSchema,
    output: BeneficiarySchema,
  },
  lookupBeneficiary: {
    route: "GET /wallet/v1/beneficiaries/by-client-id/:clientBeneficiaryId",
    input: ClientBeneficiaryLookupSchema,
    output: BeneficiarySchema,
  },
  deleteBeneficiary: {
    route: "DELETE /wallet/v1/beneficiaries/:beneficiaryId",
    input: BeneficiaryLookupSchema,
    output: NothingSchema,
  },
  previewWithdrawal: {
    route: "POST /wallet/v1/withdrawals/preview",
    input: WithdrawalPreviewRequestSchema,
    output: WithdrawalPreviewSchema,
  },
  submitWithdrawal: {
    route: "POST /wallet/v1/withdrawals",
    input: WithdrawalRequestSchema,
    output: WithdrawalSchema,
  },
  readWithdrawal: {
    route: "GET /wallet/v1/withdrawals/:withdrawalId",
    input: WithdrawalLookupSchema,
    output: WithdrawalSchema,
  },
  lookupWithdrawal: {
    route: "GET /wallet/v1/withdrawals/by-client-id/:clientWithdrawalId",
    input: ClientWithdrawalLookupSchema,
    output: WithdrawalSchema,
  },
  readConvertTerms: {
    route: "GET /wallet/v1/convert/terms",
    input: NothingSchema,
    output: ConvertTermsSchema,
  },
  quoteConversion: {
    route: "POST /wallet/v1/convert/quotes",
    input: ConvertQuoteRequestSchema,
    output: ConvertQuoteSchema,
  },
  submitConversion: {
    route: "POST /wallet/v1/convert/orders",
    input: ConvertRequestSchema,
    output: ConvertOrderSchema,
  },
  lookupConversion: {
    route: "GET /wallet/v1/convert/orders/by-client-id/:clientOrderId",
    input: ClientOrderLookupSchema,
    output: ConvertOrderSchema,
  },
  readTransactions: {
    route: "GET /wallet/v1/transactions",
    input: TransactionFilterSchema,
    output: TransactionPageSchema,
  },
  readTransaction: {
    route: "GET /wallet/v1/transactions/:transactionId",
    input: TransactionLookupSchema,
    output: TransactionSchema,
  },
} as const satisfies Readonly<
  Record<string, Readonly<{ route: WalletRoute; input: DescMessage; output: DescMessage }>>
>;

/** The body is the file itself. Everything else about it is in the address. */
export const upload = {
  route: "PUT /wallet/v1/kyc/attachments/:attachmentId",
  input: UploadRequestSchema,
  output: KycAttachmentSchema,
} as const satisfies Readonly<{ route: WalletRoute; input: DescMessage; output: DescMessage }>;
/** The answer is a file. */
export const history = {
  route: "GET /wallet/v1/transactions/export",
  input: TransactionExportRequestSchema,
} as const satisfies Readonly<{ route: WalletRoute; input: DescMessage }>;
export type HistoryRequest = Body<typeof TransactionExportRequestSchema>;
export type Attachment = Body<typeof KycAttachmentSchema>;
export type Purpose = Body<typeof UploadRequestSchema>;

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
  /** Sent once. The same file under the same number may be sent again. */
  upload: (
    purpose: Purpose,
    file: File,
    session: Session,
    signal: AbortSignal,
  ) => Promise<Attachment>;
  /** Resolves to the text of a whole file, or not at all. */
  history: (request: HistoryRequest, session: Session, signal: AbortSignal) => Promise<string>;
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
export const isZone = (zone: string) =>
  fits(() =>
    encodeWallet(TransactionExportRequestSchema, {
      from: "2026-01-01T00:00:00.000Z",
      to: "2026-01-02T00:00:00.000Z",
      zone,
      locale: "en-US",
    }),
  );
export const isDestination = (request: Input<"sendBeneficiaryMail">) =>
  fits(() => encodeWallet(BeneficiaryMailRequestSchema, request));
