"""Build and verify the internal OpenAPI contract from the typed console boundary."""
import argparse
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SRC = ROOT / "backend/internal"
DTO = SRC / "app/operations"
ROUTER = SRC / "adapters/httpapi/ops_console.go"
TARGET = ROOT / "contracts/operations.openapi.json"
FIXTURES = ROOT / "web/test/fixtures/operations.json"
MODELS = {
    "setup.page": "RulePage", "setup.change": "RuleChange", "setup.receipt": "Receipt", "setup.history": "RuleHistory",
    **{f"record.{kind}": "RuleHistory" for kind in ("QUOTE_TEMPLATE", "SCHEDULE", "RATING", "LEGACY_UNAVAILABLE")},
    **{f"approved.{kind}": "RulePage" for kind in ("QUOTE_TEMPLATE", "SCHEDULE", "RATING")},
    "history.cash": "CashPage", "history.receipt": "Receipt",
    **{f"history.{n}": "Obligation" for n in range(3)},
    "batch.first": "Batch", "batch.second": "Batch", "batch.focused": "Batch",
    "batch.summary": "Trace", "batch.follow": "Receipt", "batch.pairBatch": "Batch",
    "batch.risk": "Risk", "batch.riskItems": "Risk",
    "movement.exchange": "PreviewMovement",
    "movement.exchangePreview": "MovementPreview",
    "movement.page": "MovementPage",
    "movement.pending": "MovementPendingPage",
    "movement.receipt": "PreviewMovement",
    "movement.receiptPreview": "MovementPreview",
    "movement.receiptResponse": "Receipt",
    "movement.reversal": "Reversal",
    "movement.reversalResponse": "Receipt",
    "outbound.delivery": "PreviewMovement",
    "outbound.dictionaries": "DictionaryPage",
    "outbound.externals": "ExternalPage",
    "outbound.page": "MovementPage",
    "outbound.preview": "MovementPreview",
    "outbound.receipt": "Receipt",
    "outbound.recipients": "RecipientPage",
    "outbound.reveal": "Reveal",
    "movement.confirm": "RegisterMovement",
    "missingObligation": "ReconLine",
    **{f"literal.{name}": "ReconLine" for name in ("remote", "fill", "digits", "awaiting")},
    "difference": "ReconPage", "full": "ReconPage", "matchedZero": "ReconPage", "missing": "ReconPage", "unmapped": "ReconPage", "reopened": "ReconPage", "verified": "ReconPage",
    "journals": "JournalPage",
    "journal": "BookJournal",
    "first": "BookJournal", "last": "BookJournal",
    "cashJournal": "BookJournal",
    "balances": "BalancePage",
    "settlementPartial": "BalancePage",
    "settlement": "BalancePage",
    "fees": "BalancePage",
    "balanceExport": "BalanceExport",
    "bankEntry": "BankEntry",
    "verification": "Verification",
    "active-pairs": "ActivePairPage", "rules": "RulePage", "venue-status": "VenuePage", "checkup": "CheckupReport",
    "ruleChange": "RuleChange", "halt": "Halt", "restore": "Restore", "resume": "Resume",
    "dictionaries": "DictionaryPage", "accounts": "AccountPage", "externals": "ExternalPage",
    "recipients": "RecipientPage", "dictionaryChange": "DictionaryChange", "externalChange": "ExternalChange",
    "accountChange": "AccountChange", "recipientChange": "RecipientChange", "reveal": "Reveal",
    "context": "DeskContext", "staff": "StaffPage", "staffChange": "StaffChange", "staffChanged": "Receipt", "auditLog": "AuditLog", "tradeAudit": "AuditLog", "health": "HealthSnapshot",
    "catalogue": "Catalogue", "audit": "Audit", "batches": "BatchPage", "batch": "Batch",
    "cashPage": "CashPage", "capacity": "PartyCapacity", "obligation": "Obligation",
    "risk": "Risk", "trace": "Trace", "reviewCase": "ReviewCase", "users": "CustomerPage",
    "change": "Change", "cashEvent": "CashEvent", "reversal": "Reversal", "followup": "Followup",
    "review": "Review", "allocation": "Allocation", "userChange": "UserChange",
    "changed": "Receipt", "posted": "Receipt", "followed": "Receipt", "reviewed": "Receipt",
    "allocated": "Receipt", "userChanged": "Receipt", "issue": "Failure",
    "limitLowered": "Receipt",
    "endedCase": "ReviewCase", "hedgeResume": "HedgeResume", "resumed": "Receipt",
    "wallet.customers": "WalletCustomerPage", "wallet.application": "WalletApplication", "wallet.suspended": "WalletApplication",
    "wallet.decision": "WalletDecision", "wallet.proposal": "WalletDecision", "wallet.consent": "WalletDecision", "wallet.approval": "WalletDecision",
    "wallet.decided": "Receipt", "wallet.proposed": "Receipt",
    "wallet.recoveries": "WalletRecoveryPage", "wallet.recovery": "WalletRecovery", "wallet.released": "WalletRecovery",
    "wallet.agreement": "RecoveryDecision", "wallet.refusal": "RecoveryDecision", "wallet.agreed": "Receipt", "wallet.expired": "Receipt",
    "policy.policies": "WalletPolicyPage", "policy.proposals": "WalletProposalPage",
    "policy.policyProposal": "PolicyProposal", "policy.policyDecision": "PolicyDecision", "policy.policyStop": "PolicyStop",
    "policy.proposed": "Receipt", "policy.published": "Receipt", "policy.stopped": "Receipt",
    "wallet.fieldView": "FieldView", "wallet.fieldLook": "FieldLook", "wallet.fieldAgain": "FieldLook",
    "wallet.paperView": "PaperView", "wallet.proofView": "PaperView", "wallet.paperAgain": "Receipt",
}
REGISTRY = "OPS_CONTEXT + REGISTRY_READ"
BENEFICIARY = "OPS_CONTEXT + BENEFICIARY_READ"
BOARD = "OPS_CONTEXT + CONFIG_READ + 法人全范围"
LEAD = BOARD + " + 交易台负责人"
FINANCE = "OPS_CONTEXT + OPS_ALL_PARTIES + OPS_ALL_ACCOUNTS + "
PAYMENT = "OPS_CONTEXT + CASH_READ + REGISTRY_READ"
WALLET_POLICY = "WALLET_PAYOUT_READ，或可写入的 WALLET_PAYOUT_APPROVER、WALLET_POLICY_ADMIN、WALLET_STOP"
READ = {
    "MovementPendingPage": ("核对已独立导入、未经登记的收付组。按导入时间筛选，币种命中某一腿后返回整组。仅显示已授权组的代号，不含证明和流水原文", PAYMENT),
    "MovementPage": ("已登记资金动作，按操作、客户、日期和币种过滤", PAYMENT),
    "JournalPage": ("流水检索及关联单据", FINANCE + "JOURNAL_READ"),
    "BookJournal": ("查看凭证全部借贷分录与冲正关系", FINANCE + "JOURNAL_READ"),
    "BalancePage": ("账户余额、待结算和手续费，同一截点分页", FINANCE + "BALANCE_READ"),
    "ReconPage": ("对账批次分层、按币种或异常清单，未核实数单列", FINANCE + "RECON_READ"),
    "CheckupReport": ("检查现状或模拟开启一种已配置且关闭的法币。只定位缺项，不改变交易资格", BOARD + " + REGISTRY_READ + BENEFICIARY_READ + CHECKS_READ"),
    "ActivePairPage": ("按客户与主体查看在用币对和依赖", BOARD + " + REGISTRY_READ"),
    "VenuePage": ("场所账户与行情状态", BOARD + " + REGISTRY_READ"),
    "RulePage": ("查看全量参数、在用值和授权选项", BOARD + "。首配需另有 REGISTRY_READ，缺少时列表和单查均隐藏首配项"),
    "RuleHistory": ("按原经办人、申请号和资源号查看一次已生效的配置，旧件无完整快照时不填明细", BOARD + " + AUDIT_READ。首配需另有 REGISTRY_READ，缺少时返回 FORBIDDEN"),
    "DictionaryPage": ("查法人、场所、币种与收付通道", REGISTRY),
    "AccountPage": ("查授权范围内的账本账户", REGISTRY),
    "Account": ("按维度预览账本账户，不写库", REGISTRY + " + ACCOUNT_MANAGE"),
    "ExternalPage": ("查外部账户及账本绑定，仅返回银行尾号", REGISTRY),
    "RecipientPage": ("查授权客户或自有收款白名单", BENEFICIARY),
    "DeskContext": ("读取业务时区和限额版本", "OPS_CONTEXT"),
    "StaffPage": ("读取员工及其可管理状态", "OPS_CONTEXT + STAFF_READ + 法人全范围"),
    "AuditLog": ("查看操作、配置变更或交易审计记录", "OPS_CONTEXT + AUDIT_READ + 法人全范围。trading 另需 RISK_READ"),
    "HealthSnapshot": ("只读服务健康快照", "OPS_CONTEXT + HEALTH_READ"),
    "Catalogue": ("查询授权配置与最近一次修改", "CONFIG_READ"),
    "Audit": ("按本人操作号查变更", "原操作当前授权"),
    "Receipt": ("按本人操作号查已提交结果", "原操作当前授权"),
    "Risk": ("读取风险与估值时点。仅 RECON_READ 可见对账差异。超过 100 行或字节预算时 differences 为空，differenceSummary 给出原批次和差异总数，到对应批次分页查看", "RISK_READ"),
    "Trace": ("按关联编号查成交链", "RISK_READ"),
    "CashPage": ("按发生时间与流水号倒序读取收付。原件与冲正在同页，按字节提前分页，版本变化后从首页重读", "CASH_READ"),
    "BatchPage": ("读取对账批次列表", "RECON_READ"),
    "Batch": ("按批次或 findingId 查差异，limit 按每条来源游标和备注计数，无备注的差异计一条。备注倒序，版本、状态、总数与最近证明仍按完整批次。定位单条时不带来源游标。游标与申请人、授权版本、筛选和页长绑定，新增备注后重读首页。穿透中的 summaryOnly 批次仅含汇总", "RECON_READ"),
    "PartyCapacity": ("查机构交易能力及折算汇总。逐笔未冲正原币预存按凭证递增，需另有 CASH_READ 和 OPS_ALL_ACCOUNTS。后续页绑定同一财务快照", "SETTLEMENT_READ"),
    "Obligation": ("按收付时间与流水号倒序读取，凭据内按核销时间与序号倒序。单凭据可跨页，续页重复来源并附后续核销。limit 计来源与核销组合，版本变化后从首页重读", "SETTLEMENT_READ"),
    "ReviewCase": ("查看外单及最新已核实证据", "EXTERNAL_READ"),
    "CustomerPage": ("查明确授权客户下的账号", "USER_ADMIN"),
    "WalletCustomerPage": ("钱包客户列表。姓名与邮箱已脱敏，UID 与申请号只做精确匹配。未开户或没有余额权限时 balance 为 null", "WALLET_CUSTOMER_READ 或 WALLET_COMPLIANCE。余额另需 BALANCE_READ"),
    "WalletApplication": ("开户申请某一版本的脱敏资料、附件状态、事件链与送审进度，省略 version 为最新版。待第二人决定的复核单不含原因", "WALLET_COMPLIANCE"),
    "WalletRecoveryPage": ("恢复申请列表，只说明是否已有一人同意，不含人员编号与理由。满 7 天即显示 EXPIRED", "WALLET_CUSTOMER_READ 或 WALLET_COMPLIANCE"),
    "WalletRecovery": ("一份恢复申请、随附证件与可比对的开户证件的状态。第一人的理由在作出决定后才显示。不含活体核验", "WALLET_COMPLIANCE"),
    "WalletPolicyPage": ("钱包提现阈值、费率、停发开关与对账数值当前生效的版本，每个序列都列出。没有版本时 version 为 0、content 为 null，不给默认值，能停用的序列按停用处理", WALLET_POLICY),
    "WalletProposalPage": ("钱包策略的提议，新的在前。已发布的提议即版本历史。STALE 表示提出之后版本已变，或该序列已被停用，后者的 decidedBy 与 decisionReason 是停用人与停用理由。EXPIRED 表示满 7 天无人决定", WALLET_POLICY),
}
WRITE = {
    "PreviewMovement": ("核对已发生的收付与凭据，预览全部分录、净额与警告，不占用申请号", PAYMENT + " + CASH_REGISTER。付款须有 BENEFICIARY_READ，银行付款另需 BANK_REVEAL"),
    "RegisterMovement": ("按原预览提交完整动作。所有腿同成同败，登记不会发出转账", PAYMENT + " + CASH_REGISTER。付款须有 BENEFICIARY_READ，银行付款另需 BANK_REVEAL"),
    "BalanceExport": ("导出本次筛选的完整快照，首次响应携带文件，重查只返回回执", FINANCE + "BALANCE_READ + BALANCE_EXPORT"),
    "BankEntry": ("按批次截点补录或修正外部银行观测，不写账", FINANCE + "RECON_READ + RECON_BANK"),
    "Verification": ("录入一笔有独立证据的差异核实，不消除原差异", FINANCE + "RECON_READ + RECON_VERIFY"),
    "RuleChange": ("按原值和版本变更授权参数，首配保持法币关闭", LEAD + " + RULE_MANAGE + resourceId。首配还需 REGISTRY_READ、法人与全部关联资源权限及独立核验"),
    "Halt": ("紧急停发新增对冲", LEAD + " + HALT"),
    "Resume": ("核验全部发送节点和独立证据后恢复", LEAD + " + RESUME_SENDING"),
    "Restore": ("核对止损和持仓版本后恢复风险带", LEAD + " + RESUME_RISK + resourceId"),
    "DictionaryChange": ("创建、改名或停用字典项", REGISTRY + " + DICTIONARY_MANAGE"),
    "ExternalChange": ("创建或停用外部账户及其逐币账本", REGISTRY + " + EXTERNAL_MANAGE"),
    "AccountChange": ("手动创建或停用授权账本账户", REGISTRY + " + ACCOUNT_MANAGE"),
    "RecipientChange": ("新增或停用收款白名单项", BENEFICIARY + " + RECIPIENT_MANAGE"),
    "Reveal": ("一次性查看原号，重试仅返回回执", "OPS_CONTEXT + BANK_REVEAL + 目标读取权"),
    "StaffChange": ("变更已完成安全登记的员工", "OPS_CONTEXT + STAFF_ADMIN + STAFF_READ + 法人全范围"),
    "Change": ("更新当前授权的配置项", "CONFIG_READ + resourceId"),
    "UserChange": ("管理已线下绑定凭据的客户账号", "USER_ADMIN"),
    "CashEvent": ("仅重放升级前已提交的历史收付，新增登记使用 /movements，旧路径新单返回 422 MOVEMENT_REQUIRED", PAYMENT + " + CASH_REGISTER"),
    "Reversal": ("按核实的冲回证据追加冲正", PAYMENT + " + JOURNAL_READ + CASH_REVERSE + OPS_ALL_PARTIES + OPS_ALL_ACCOUNTS"),
    "Followup": ("追加差异跟进记录", "RECON_READ + RECON_FOLLOWUP"),
    "Review": ("按原单和证据编号核查外部回报", "EXTERNAL_READ + EXTERNAL_REVIEW"),
    "HedgeResume": ("确认原外单终态后恢复对冲。只唤醒持仓，按当前敞口另算新单，不重发原单", "EXTERNAL_READ + 法人全范围 + 交易台负责人 + RESUME_SENDING"),
    "WalletDecision": ("开户申请的人工决定。解除暂停与解锁最终拒绝须两名不同人员同意，单据满 7 天即过期（待合规确认）。供应商的结论不能由人工改成通过。通过前本人须按当前版本看完全部附件并逐项确认清单，否则答 KYC_REVIEW_INCOMPLETE。本机不能预览附件时答 PREVIEW_UNAVAILABLE", "WALLET_COMPLIANCE，操作人编号须为小写"),
    "RecoveryDecision": ("恢复申请的复核。同意须两名不同人员，驳回一人即可。同意须带页面所见的 expectedVersion，与现状不符答 RECOVERY_STALE，本人再次同意答 SAME_PERSON。满 7 天的申请以成功结果答 SECOND_REVIEW_EXPIRED。找回两步验证的申请，两人都须看完申请证件与比对证件，否则答 DOCUMENTS_NOT_VIEWED。本机不能预览附件时答 PREVIEW_UNAVAILABLE，只能驳回", "WALLET_COMPLIANCE，操作人编号须为小写"),
    "FieldView": ("查看一组开户资料的完整内容，逐次记录", "WALLET_COMPLIANCE，操作人编号须为小写"),
    "PaperView": ("查看开户或恢复附件的一页图像，逐次记录", "WALLET_COMPLIANCE，操作人编号须为小写"),
    "PolicyProposal": ("提议钱包策略的新版本，不改变当前生效的版本。内容须写全该类的每一列。与当前版本相同答 POLICY_SAME，expectedVersion 已变答 VERSION_CONFLICT。7 天内无人批准即过期", "WALLET_POLICY_ADMIN，操作人编号须为小写"),
    "PolicyDecision": ("决定一份提议。另一人同意即发布并立即生效，任一人可驳回，提议人驳回自己的提议即撤回。提议人不能批准自己的提议，答 SAME_PERSON。FIRST_REVIEW_LAPSED 表示提议人在提出之后曾离职或失去授权，重新授权也不恢复，须重新提议。提出之后版本已变，或该序列已被停用，批准答 VERSION_CONFLICT", "WALLET_POLICY_ADMIN，操作人编号须为小写"),
    "PolicyStop": ("由一人立即停用，不等第二人，也不核对页面所见的版本。阈值归零后全部提现转人工，其余字段保持不变。已停用或没有版本时以成功结果答 UNCHANGED。该序列此前未决的提议一律随之作废。恢复须重新提议并由另一人批准。答 503 且错误码为 STOP_NOT_TAKEN 时确定没有停用，应显示“没有停用”并用原操作号立即重发，不得当作结果未知", "WALLET_STOP，操作人编号须为小写"),
    "Allocation": ("分配已核实收付，仅回本次核销与当时汇总。完整记录按履约单号分页查询", "SETTLEMENT_READ + SETTLEMENT_ALLOCATE"),
}
ERRORS = {
    "400": "请求字段、路径或类型不合法", "401": "会话失效", "403": "未授权或跨站请求",
    "404": "授权范围内未找到", "409": "版本冲突、歧义或重复事实",
    "422": "配置、证据或核销数量不符合约束", "429": "请求超过限制",
    "503": "服务不可用或提交结果未知。只允许查询原操作号。错误码为 STOP_NOT_TAKEN 时例外，确定没有停用，用原操作号立即重发",
}
FIAT_CODES = ["AUD", "CAD", "CHF", "EUR", "GBP", "HKD", "JPY", "SGD", "USD"]
WALLET_ACTIONS = ["APPROVE", "REJECT", "SUSPEND", "RESUME", "CLOSE", "RETRY", "RELEASE"]
RECOVERY = {
    "kind": ["LOST_TOTP", "LOST_FUND_PASSWORD"],
    "status": ["PENDING_REVIEW", "APPROVED", "REJECTED", "EXPIRED", "SUPERSEDED"],
}
WALLET = {
    "kind": ["", "INDIVIDUAL", "BUSINESS"],
    "content": ["SHOWN", "NONE", "LOCKED", "UNREADABLE", "UNKNOWN"],
    "group": ["UNSUBMITTED", "PENDING", "APPROVED", "REJECTED", "OTHER"],
    "status": ["UNSUBMITTED", "PENDING_INTERNAL", "APPROVED_INTERNAL", "REJECTED_INTERNAL", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR", "REJECTED_KYC_VENDOR",
               "PENDING_VA_PROVIDER", "REJECTED_VA_PROVIDER", "VA_OPENED", "ALLOCATING_ADDRESSES", "PROVISIONING_REVIEW", "ACTIVE", "SUSPENDED", "CLOSED", "RENEWED"],
}
POLICY = {
    "WITHDRAW_LIMITS": ["USD", "USDT"],
    "WITHDRAW_FEES": ["USD_ABA", "USD_SWIFT/SHA", "USD_SWIFT/OUR", "ERC20", "TRC20", "SOL"],
    "WALLET_CONTROL": ["WITHDRAWAL", "PAYOUT"],
    "RECON_LIMITS": ["WALLET"],
}
PROPOSAL = ["PROPOSED", "PUBLISHED", "REJECTED", "WITHDRAWN", "STALE", "EXPIRED"]
ENUMS = {
    "ReviewPage.source": ["LIVE", "RECEIPT"],
    "ReviewFill.comparison": ["NEW", "SAME", "DIFFERENT"],
    "ReviewPreview.status": ["ACCEPTED", "PARTIAL", "FILLED", "CANCELED", "REJECTED"],
    "ReviewResume.status": ["REQUIRED", "CONFIRMED"],
    "ReviewResume.terminal": ["CANCELED", "REJECTED", "FILLED"],
    "HedgeResume.terminal": ["CANCELED", "REJECTED", "FILLED"],
    "RuleHistory.status": ["RECORDED", "LEGACY_UNAVAILABLE"],
    "InspectionFinding.severity": ["RED", "YELLOW"],
    "DictionaryChange.action": ["CREATE", "RENAME", "DISABLE"],
    "DictionaryChange.kind": ["ENTITY", "VENUE", "CURRENCY", "CHANNEL"],
    "DictionaryChange.channelType": ["BANK", "CHAIN"],
    "ExternalChange.action": ["CREATE", "DISABLE"],
    "ExternalChange.kind": ["CEX", "BROKER", "BANK"],
    "AccountChange.action": ["CREATE", "DISABLE"],
    "RecipientChange.action": ["CREATE", "DISABLE"],
    "RecipientChange.ownerKind": ["CUSTOMER", "OWN"],
    "Reveal.action": ["REVEAL"], "Reveal.target": ["RECIPIENT", "EXTERNAL"],
    "StaffMember.role": ["operator", "ops-reader", "dealer"],
    "StaffChange.role": ["operator", "ops-reader", "dealer"],
    "HealthCard.state": ["ONLINE", "OFFLINE", "UNKNOWN", "TIMEOUT", "DISCONNECTED"],
    "LogEntry.result": ["SUCCESS", "DENIED", "FAILED", "EXECUTION_MISMATCH", "VERIFY"],
    "TradeAudit.channel": ["TRADER", "CUSTOMER"],
    "QuoteAdjustment.side": ["BUY", "SELL"],
    "Customer.role": ["customer", "platform-reader"],
    "UserChange.role": ["customer", "platform-reader"],
    "CashEvent.direction": ["IN", "OUT"], "CashEvent.purpose": ["RECEIPT", "DEPOSIT", "DELIVERY"],
    "Finding.state": ["OPEN", "RECHECK"], "Check.state": ["MATCH", "EMPTY", "ALERT"],
    "Capacity.status": ["READY", "MISSING", "FROZEN", "LIMIT", "NEAR", "GAP"],
    "Source.purpose": ["RECEIPT", "DEPOSIT", "DELIVERY"], "Source.direction": ["IN", "OUT"],
    "Obligation.reviewReason": ["OVERDUE", "EARLY_DELIVERY", "REVERSED", "DISPUTED"],
    "Obligation.state": ["RECEIVABLE", "PARTIAL", "DELIVERY", "DELIVERING", "CLOSED", "REVIEW"],
    "Leg.type": ["SPOT", "FX", "ANCHOR"],
    "Receipt.status": ["APPLIED", "ACK", "DUPLICATE", "VERIFY", "EXECUTION_MISMATCH", "SECOND_REVIEW_AWAITED", "SECOND_REVIEW_REFUSED", "SECOND_REVIEW_EXPIRED", "PROPOSED", "PUBLISHED", "REJECTED", "UNCHANGED"],
    **{f"{model}.{name}": values for name, values in WALLET.items() for model in ("WalletCustomer", "WalletApplication")},
    "WalletApplication.purpose": ["OPENING", "RENEWAL"],
    "WalletApplication.userStatus": ["ACTIVE", "DISABLED"],
    "WalletApplication.accountStatus": ["", "PROVISIONING", "ACTIVE", "SUSPENDED"],
    "WalletApplication.actions": WALLET_ACTIONS,
    "WalletDecision.action": WALLET_ACTIONS, "WalletDecision.consent": ["", "AGREE", "REFUSE"],
    "WalletField.tier": ["BASIC", "PII", "SENSITIVE"],
    "WalletPaper.state": ["QUARANTINED", "CLEAN", "REJECTED", "PURGED"],
    "WalletEvent.source": ["CUSTOMER", "OPERATOR", "KYC_VENDOR", "VA_PROVIDER", "SYSTEM"],
    "WalletReview.action": ["RESUME", "RELEASE"],
    "WalletReview.state": ["PENDING", "APPROVED", "REJECTED", "EXPIRED"],
    "WalletStep.status": ["PENDING", "SENDING", "UNKNOWN", "DONE", "FAILED"],
    "WalletChannel.status": ["ONLINE", "DEGRADED", "DISCONNECTED", "UNKNOWN"],
    **{f"{model}.{name}": values for name, values in RECOVERY.items() for model in ("WalletRecoveryItem", "WalletRecovery")},
    "WalletRecovery.userStatus": ["ACTIVE", "DISABLED"],
    "WalletRecovery.applicationStatus": ["", *WALLET["status"][1:]],
    "WalletRecovery.actions": ["AGREE", "REFUSE"], "RecoveryDecision.consent": ["AGREE", "REFUSE"],
    "WalletRecovery.blocked": ["", "CONFLICT", "SAME_PERSON", "ATTACHMENT_NOT_READY", "NO_ENROLLED_DOCUMENT", "DOCUMENTS_NOT_VIEWED", "PREVIEW_UNAVAILABLE"],
    "WalletApplication.preview": ["READY", "UNAVAILABLE"], "WalletRecovery.preview": ["READY", "UNAVAILABLE"],
    "Receipt.notice": ["BAND_TIGHTENED"],
    **{f"{model}.{name}": values for name, values in (("kind", list(POLICY)), ("key", sum(POLICY.values(), []))) for model in ("WalletPolicy", "WalletProposal", "PolicyProposal")},
    "WalletProposal.status": PROPOSAL, "WalletProposal.actions": ["AGREE", "REFUSE"], "PolicyDecision.consent": ["AGREE", "REFUSE"],
    "PolicyStop.kind": ["WITHDRAW_LIMITS", "WALLET_CONTROL"], "PolicyStop.key": POLICY["WITHDRAW_LIMITS"] + POLICY["WALLET_CONTROL"],
}
ID = r"^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$"
TRADE_SUBJECT = r"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$"
NUM = r"^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$"
STAMP = r"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$"


def require(condition, msg):
    if not condition:
        raise ValueError(msg)


def ref(name):
    return {"$ref": "#/components/schemas/" + name}


LINK_CURSOR = {"type": "string", "maxLength": 77, "pattern": r"^L\.[1-9][0-9]{0,9}\.[a-f0-9]{64}$"}


PROFILE_KEY = r"^(?:SCHEDULE|RATING|QUOTE_TEMPLATE|PAIR_SETUP)-[0-9a-f]{24}$"
SETUP_KEY = {"type": "string", "pattern": r"^PAIR_SETUP-[0-9a-f]{24}$"}
OTHER_PROFILE = {"type": "string", "pattern": r"^(?:SCHEDULE|RATING|QUOTE_TEMPLATE)-[0-9a-f]{24}$"}
SETUP_ALIAS = {"type": "string", "pattern": r"^(?!UNCONFIGURED$)" + ID[1:]}
FINGERPRINT = {"type": "string", "pattern": r"^[0-9a-f]{64}$"}


def projection(**properties):
    """Additional constraints for selected fields of a complete schema."""
    return {"required": list(properties), "properties": properties}


def approved_models():
    """Map the Go tagged union explicitly. Never make the payload an open object."""
    raw = structures("app/policyboard/detail.go")
    raw.update(structures("app/policyboard/setup.go"))
    expected = {
        "RuleDetail": "fingerprint current options", "Selection": "setup multiplier value tiers",
        "SetupDetail": "currency fiatVersion spot fx fxOp quantityScale priceScale amountScale always sessions anchorAsset anchorRate depegLower depegUpper holdingLimit until subjects",
        "SetupSubject": "subject pairBps globalBps manualBps longUsd shortUsd ttlMs settleWithinUs singleUse tiers routes",
        "SetupRoute": "instrument venue account customerBps",
        "Tier": "through extraBps", "Schedule": "zone always sessions pauses maxLevels", "Window": "start end",
    }
    for name, fields in expected.items():
        require(re.findall(r'json:"([A-Za-z]+)', raw[name]) == fields.split(), "changed approved fields " + name)
    require("*Schedule" in raw["Selection"], "missing embedded schedule")
    applied = "kind resourceId party subject pair venue instrument account boardBefore boardAfter sourceBefore sourceAfter detailFingerprint current selected"
    require(re.findall(r'json:"([A-Za-z]+)', raw["AppliedRule"]) == applied.split(), "changed historical rule projection")
    require(len(re.findall(r'\bSelection\s+', raw["AppliedRule"])) == 2, "historical parameter types")

    def fields(**items):
        return {"type": "object", "additionalProperties": False, "properties": items, "required": list(items)}

    def array(item, minimum=0, maximum=None):
        schema = {"type": "array", "minItems": minimum, "items": item}
        if maximum is not None:
            schema["maxItems"] = maximum
        return schema

    def choice(current, allowed, limit):
        return fields(fingerprint=FINGERPRINT, current=ref(current), options=array(ref(allowed), 0, limit))

    name = {"type": "string", "pattern": ID}
    # At most 38 digits (the decimal point does not count).
    decimal = {"type": "string", "pattern": r"^(?!(?:[.]?[0-9]){39})" + NUM[1:]}
    positive = {**decimal, "pattern": r"^(?=.*[1-9])" + decimal["pattern"][1:]}
    instant = {"type": "string", "format": "date-time", "pattern": STAMP.replace("{3}", "{6}")}
    levels = ref("PolicyTier")
    windows = array(ref("PolicyWindow"))

    instrument = {"type": "string", "pattern": r"^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$"}
    account_name = {"type": "string", "pattern": TRADE_SUBJECT}
    empty_text = {"const": ""}
    maybe_pair = {"oneOf": [empty_text, instrument]}
    basis = {"oneOf": [empty_text, {**decimal, "pattern": r"^(?![0-9]{5})" + decimal["pattern"][1:]}]}
    digits = {"type": "integer", "minimum": 0, "maximum": 18}
    duration = {"type": "string", "pattern": r"^[1-9][0-9]{0,17}$"}
    setup_models = {
        "SetupRoute": fields(instrument=instrument, venue={"type": "string", "pattern": r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$"},
                             account=account_name, customerBps=basis),
        "SetupSubject": fields(subject=account_name, pairBps=basis, globalBps=basis, manualBps=basis,
                               longUsd=positive, shortUsd=positive, ttlMs=duration, settleWithinUs=duration,
                               singleUse={"type": "boolean"}, tiers=array(levels, 1, 4), routes=array(ref("SetupRoute"), 0, 16)),
        "SetupDetail": {
            **fields(currency={"type": "string", "enum": FIAT_CODES},
                     fiatVersion={"type": "string", "pattern": r"^(?:0|[1-9][0-9]{0,17})$"},
                     spot=maybe_pair, fx=maybe_pair, fxOp={"type": "string", "enum": ["NONE", "MULTIPLY", "DIVIDE"]},
                     quantityScale=digits, priceScale=digits, amountScale={"type": "integer", "minimum": 0, "maximum": 2},
                     always={"type": "boolean"}, sessions=array(ref("PolicyWindow"), 0, 128),
                     anchorAsset={"type": "string", "enum": ["BTC", "ETH", "USDT"]},
                     anchorRate=positive, depegLower=positive, depegUpper=positive, holdingLimit=positive,
                     until=instant, subjects=array(ref("SetupSubject"), 1, 8)),
            "if": {"properties": {"always": {"const": True}}},
            "then": {"properties": {"sessions": array(ref("PolicyWindow"), 0, 0), "fx": empty_text}},
            "else": {"properties": {"sessions": array(ref("PolicyWindow"), 1, 128)}},
            "description": "报价法币须与币对一致。JPY 金额零位，其他法币两位。USD 无兑换腿，EUR、GBP、AUD 除以对美元汇率，其余乘以美元对该币汇率。每个主体须覆盖完整路线，主体唯一且包含客户。主表、估值与客户策略取最早有效截止，不含该时点。法币仍关闭。",
        },
        "UnconfiguredPair": fields(value={"const": "UNCONFIGURED"}),
        "ApprovedPair": fields(value=SETUP_ALIAS, setup=ref("SetupDetail")),
        "PairSetupDetail": fields(fingerprint=FINGERPRINT, current=ref("UnconfiguredPair"),
                                  options=array(ref("ApprovedPair"), 1, 16)),
    }

    def history(kind, before, after):
        # History has *one* applied option and no editable alternatives.
        rev = {"type": "string", "pattern": r"^[1-9][0-9]{0,18}$"}
        account = {"type": "string", "pattern": r"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$"}
        pair = {"type": "string", "pattern": r"^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$"}
        empty = {"const": ""}
        venue = kind == "SCHEDULE"
        policy = kind == "QUOTE_TEMPLATE"
        setup = kind == "PAIR_SETUP"
        return fields(
            kind={"const": kind}, resourceId={"type": "string", "pattern": "^" + kind + r"-[0-9a-f]{24}$"},
            party=empty if venue else account, subject=account if policy else empty, pair=pair if policy or setup else empty,
            venue=account if venue else empty, instrument=pair if venue else empty, account=account if venue else empty,
            boardBefore=rev, boardAfter=rev, sourceBefore={"const": "0"} if setup else empty if venue else rev,
            sourceAfter={"const": "1"} if setup else empty if venue else rev,
            detailFingerprint=FINGERPRINT, current=ref(before), selected=ref(after),
        )
    return {
        **setup_models,
        "AppliedRule": {
            "oneOf": [history("PAIR_SETUP", "UnconfiguredPair", "ApprovedPair"),
                      history("QUOTE_TEMPLATE", "CurrentTemplate", "ApprovedTemplate"),
                      history("RATING", "CurrentRating", "ApprovedRating"),
                      history("SCHEDULE", "PolicySchedule", "PolicySchedule")],
            "description": "本次总表和独立来源的相邻版本。场所时段只使用总版。只能返回当时的原值和实际选择。",
        },
        "PolicyTier": fields(through=positive, extraBps={**decimal, "pattern": r"^(?![0-9]{5})" + decimal["pattern"][1:]}),
        "CurrentTemplate": fields(value={"type": "string", "pattern": r"^(?:[A-Za-z0-9][A-Za-z0-9_-]{0,63})?$"},
                                  tiers=array(levels, 1, 5)),
        "ApprovedTemplate": fields(value=name, tiers=array(levels, 1, 4)),
        "PolicyWindow": fields(start=instant, end=instant),
        "PolicySchedule": {
            **fields(value=name, zone={"type": "string", "const": "UTC"}, always={"type": "boolean"},
                     sessions=windows, pauses=windows, maxLevels={"type": "integer", "minimum": 1, "maximum": 1000}),
            "if": {"properties": {"always": {"const": True}}},
            "then": {"properties": {"sessions": array(ref("PolicyWindow"), 0, 0)}},
            "else": {"properties": {"sessions": array(ref("PolicyWindow"), 1)}},
        },
        "CurrentRating": fields(value={"type": "string", "pattern": r"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$"}, multiplier=positive),
        "ApprovedRating": fields(value=name, multiplier=positive),
        "TemplateDetail": choice("CurrentTemplate", "ApprovedTemplate", 32),
        "RatingDetail": choice("CurrentRating", "ApprovedRating", 32),
        "ScheduleDetail": choice("PolicySchedule", "PolicySchedule", 128),
        "RuleDetail": {
            "oneOf": [ref("TemplateDetail"), ref("RatingDetail"), ref("ScheduleDetail"), ref("PairSetupDetail")],
            "description": "仅按资源编号单查时提供。当前值和候选顺序逐一对应规则。数量严格递增，附加点差不递减且小于 10000 基点。营业和暂停窗口以 UTC 记录，各自按时间顺序、左闭右开且不重叠。全天营业时 sessions 为空，仍要核对暂停时段。",
        },
    }


def policy_models():
    """The columns of every kind of wallet policy, compared with the Go rules that check them."""
    source = (DTO.parent / "walletpolicy/policy.go").read_text()
    names = dict(re.findall(r'^\t(\w+)\s+= "([A-Z_]+)"$', source, re.M))
    series = {names[name]: json.loads("[" + keys + "]") for name, keys in re.findall(r"^\t\{(\w+), \[\]string\{([^}]*)\}", source, re.M)}
    require(series == POLICY, "changed series of the wallet policies")
    number = {"type": "string", "pattern": NUM, "maxLength": 39}

    def fields(description, **columns):
        return {"type": "object", "additionalProperties": False, "description": description, "properties": columns, "required": list(columns)}

    out = {
        "WalletLimitContent": fields(
            "一个币种的提现阈值。四项额度须满足单笔不高于单客户日累计与全局小时累计，后两者不高于全局日累计。四项全为 0 即全部转人工",
            single_limit={**number, "description": "免人工的单笔上限，含费"}, client_day_limit={**number, "description": "单客户 24 小时内免人工的累计上限，含费"},
            global_hour_limit={**number, "description": "全局 1 小时内免人工的累计上限，含费"}, global_day_limit={**number, "description": "全局 24 小时内免人工的累计上限，含费"},
            target_cooldown_hours={"type": "string", "pattern": "^(0|[1-9][0-9]{0,2})$", "description": "目标首次经人工核验后，再满多少小时才可免人工，0 到 720。没有核验过的目标一律转人工"},
            review_single_limit={"anyOf": [number, {"type": "null"}], "description": "人工审核时一人可批的单笔上限，含费。null 表示尚无定值，每笔都须两人"}),
        "WalletFeeContent": fields(
            "一条轨道的提现费率。费用按 fixed_fee + 申请总额 × fee_rate 计算，向上取到最小单位。最低金额须高于其费用",
            fixed_fee={**number, "description": "每笔固定费用"}, fee_rate={"type": "string", "pattern": r"^0(\.[0-9]{1,8})?$", "description": "比例，小于 1，最多 8 位小数"},
            min_amount={**number, "description": "含费的申请总额下限"}, max_amount={**number, "description": "含费的申请总额上限"}),
        "WalletControlContent": fields("停发开关", halted={"type": "string", "enum": ["true", "false"]}),
        "WalletReconContent": fields(
            "钱包对账数值，时间以秒计。null 表示尚无定值，即没有宽限：余额按过期、等待按差异、日终按缺失处理",
            zone={"type": "string", "pattern": "^(UTC|[A-Z][A-Za-z_]{1,31}(/[A-Z][A-Za-z0-9_+-]{1,31}){1,2})$", "description": "业务日所用时区，IANA 名称"},
            window_seconds={"anyOf": [{"type": "string", "pattern": "^[1-9][0-9]{0,4}$"}, {"type": "null"}], "description": "业务日结束后多久内仍可更新日终结果，最长 82800，即最短一天的 23 小时"},
            **{name: {"anyOf": [{"type": "string", "pattern": "^[1-9][0-9]{0,9}$"}, {"type": "null"}], "description": text} for name, text in (
                ("statement_seconds", "外部余额的最长时龄"), ("health_seconds", "通道探活的最长时龄"),
                ("kyt_pending_seconds", "充值等待 KYT 筛查"), ("confirming_lag_seconds", "充值等待确认数"), ("payout_listed_seconds", "外部已列出付款而本地未入账"),
                ("cost_listed_seconds", "外部已列出通道成本而本地未入账"), ("return_listed_seconds", "外部已列出退汇而本地未入账"),
                ("booked_ahead_seconds", "本地已入账而外部未列出"), ("platform_unclaimed_seconds", "平台自有资金尚未认领"))}),
    }
    columns = {name for model in out.values() for name in model["properties"]}
    require(columns == set(re.findall(r'r\.(?:number|maybe|seconds)\("(\w+)"', source)) | {"halted", "zone"}, "changed columns of the wallet policies")
    return out


def review_cursor(prefix, optional=False):
    marker = prefix + r"\.F1\.[1-9][0-9]{0,9}\.[0-9a-f]{64}"
    return {"type": "string", "maxLength": 80, "pattern": "^(" + marker + (")?$" if optional else ")$")}


def review_origin(source):
    page = {"required": ["source"], "properties": {"source": {"const": source}}}
    return {"page": {"required": ["page"], "properties": {"page": page}}}


def field_type(model, name, go):
    if model == "TracePage":
        if go == "int":
            return {"type": "integer", "minimum": 1 if name in ("take", "total") else 0,
                    "maximum": 400 if name == "take" else 2**31 - 1}
        if name == "snapshot":
            return FINGERPRINT
        if name == "nextCursor":
            return review_cursor("T", True)
    if model == "ReviewPage":
        if go == "int":
            return {"type": "integer", "minimum": 1 if name == "take" else 0,
                    "maximum": 50 if name == "take" else 2**31 - 1}
        if name == "snapshot":
            return FINGERPRINT
        if name == "nextCursor":
            return review_cursor("[LR]", True)
    if go == "walletpolicy.Columns":
        content = [ref(x) for x in ("WalletLimitContent", "WalletFeeContent", "WalletControlContent", "WalletReconContent")]
        if model == "WalletPolicy":
            return {"oneOf": [*content, {"type": "null"}], "description": "没有版本时为 null，不是 0"}
        return {"oneOf": content}
    if model == "RuleHistory" and name == "detail":
        require(go == "policyboard.AppliedRule", "invalid historical rule selection")
        return ref("AppliedRule")
    if model == "RuleChange" and name == "detailFingerprint":
        require(go == "string", "invalid detail fingerprint")
        return {**FINGERPRINT, "description": "法币首配、报价模板、场所时段与机构评级变更必须回传本次单查原摘要。其他参数禁止携带。"}
    if model == "Rule" and name == "detail":
        require(go == "RuleDetail", "invalid rule detail")
        return ref(go)
    if model == "BookJournal" and name == "linkCount" and go == "int":
        return {"type": "integer", "minimum": 51, "maximum": 2**31 - 1,
                "description": "去重后的关联总数。仅超过 50 条时每页返回，分录始终完整。"}
    if model == "BookJournal" and name == "nextLinkCursor" and go == "string":
        return {**LINK_CURSOR, "description": "取同一凭证下一页关联的游标，末页省略。与流水列表游标分开。"}
    if go == "[]byte" and model == "Download":
        return {"type": "string", "contentEncoding": "base64", "minLength": 4, "maxLength": 11184812}
    if go == "int" and model == "Download" and name == "rows":
        return {"type": "integer", "minimum": 0, "maximum": 2**31-1}
    if model == "CheckupReport" and name == "simulatedCurrency":
        require(go == "string", "invalid fiat preview target")
        return {"type": "string", "enum": ["", *FIAT_CODES], "description": "现状为空串。预演必须与查询币种一致且在候选中。"}
    if model == "CheckupReport" and name == "candidates":
        require(go == "[]string", "invalid fiat preview list")
        return {"type": "array", "items": {"type": "string", "enum": FIAT_CODES}, "uniqueItems": True,
                "maxItems": len(FIAT_CODES), "description": "当前法人已配置且关闭的法币，按代码严格升序，允许为空。"}
    if model in ("WalletDecision", "WalletEvent") and name == "checklist":
        require(go == "[]string", "invalid checklist")
        return {"type": "array", "items": {"type": "string", "pattern": "^[a-z][a-zA-Z0-9]{0,39}$"}, "uniqueItems": True, "maxItems": 30,
                "description": "通过时逐项确认的编号，须与该版清单完全一致，否则答 KYC_REVIEW_INCOMPLETE。其余动作为空"}
    if go.startswith("[]"):
        return {"type": "array", "items": field_type(model, name, go[2:])}
    if go == "any":
        require(model == "Receipt" and name == "current", "unexpected open model")
        return {"oneOf": [ref("ArchivedReviewCase"), ref("LegacyReviewCase"), ref("ArchivedObligation"), ref("MovementCurrent")]}
    if go == "int" and model == "CheckupReport" and name in ("red", "yellow"):
        return {"type": "integer", "minimum": 0, "maximum": 2**31 - 1}
    if model == "Alert" and name == "observedOnly":
        require(go == "bool", "invalid alert observation marker")
        return {"type": "boolean", "description": "为 true 时 since 必须等于本次风险快照 asOf，仅记录观察时点，不能推断告警起点或通知送达。"}
    if model == "WalletApplication" and name == "disputed":
        return {"type": "boolean", "description": "身份核验机构对这位客户的结论互相矛盾，因此 actions 不含 RESUME。待决的恢复复核单仍可不同意或撤回。只在申请原本可以恢复时才核对"}
    if go in ("int", "bool"):
        return {"type": "boolean"} if go == "bool" else {"type": "integer", "minimum": 0, "maximum": 18}
    if go != "string":
        return ref(go.removeprefix("registry."))
    spec = {"type": "string"}
    if model + "." + name in ENUMS:
        spec["enum"] = ENUMS[model + "." + name]
    if name in ("asOf", "serverTime", "expiresAt", "filledAt", "at", "effectiveAt", "since", "dueAt", "checkedAt", "lastEvent"):
        micro = model in ("ReconPage", "Resolution", "BankEntry", "ActivePairPage", "VenuePage", "RulePage", "CheckupReport", "InspectionFinding")
        if model == "Obligation" and name == "dueAt":
            micro = True
            spec["description"] = "原履约截止时间，UTC 六位小数。状态和待复核原因由服务端按当前截点判定。"
        spec.update(format="date-time", pattern=STAMP.replace("{3}", "{6}") if micro else STAMP)
    if model.startswith("Wallet") and name.endswith("At"):
        spec.update(format="date-time", pattern=STAMP)
    if model in ("WalletCustomer", "WalletApplication") and name in ("version", "latestVersion", "revision", "schemaVersion"):
        spec.update(pattern="^[1-9][0-9]*$" if model == "WalletApplication" else "^([1-9][0-9]*)?$")
    if model == "WalletChecklist" and name == "version":
        spec.update(pattern="^[1-9][0-9]*$", description="初审清单的版本。confirmed 为 false 时页面须标「待合规确认」")
    if model == "WalletField" and name == "section":
        spec.update(pattern="^[A-Z]{0,40}$", description="查看完整资料时按这一组打开。未打码的字段为空")
    if model == "PlainField" and name == "field":
        spec.update(description="字段编号。备注为 EVENT:<事件 revision>，两人单为 REVIEW:<pairId>:REASON 或 REVIEW:<pairId>:DECISION")
    if model == "WalletRecovery" and name == "version":
        spec.update(pattern="^([1-9][0-9]*)?$", description="enrolled 所属的开户申请版本。没有可比对的证件时为空")
    if model in ("WalletPolicy", "WalletProposal") and name in ("version", "expectedVersion", "currentVersion", "publishedVersion"):
        spec.update(pattern="^(0|[1-9][0-9]*)$", description="0 表示尚未发布" if name in ("version", "publishedVersion") else "0 表示当时没有版本")
    if model == "WalletRecovery" and name == "revision":
        spec.update(pattern="^[1-9][0-9]*$", description="同意状态的版本。有人同意、同意作废都会变大。偶数表示已有一人同意有效，再有一人同意即生效")
    if model == "WalletRecovery" and name == "blocked":
        spec.update(description="当前人员不能同意的原因。留空即可以同意，或申请已经结束。提交时服务端重新核对。")
    if model == "WalletCustomer" and name == "balance":
        spec.update(pattern=NUM, description="USD 可用余额。没有账户或没有权限时为 null，与零不同。")
    if name == "content" and model in ("WalletCustomer", "WalletApplication"):
        spec.update(description="SHOWN 可显示。NONE 尚未提交。LOCKED 本进程没有密钥。UNREADABLE 现有密钥解不开。UNKNOWN 不认识该版字段表，不用其他版本代替。")
    if model in ("ReviewCase", "ReviewPreview", "ReviewFill") and name in ("clientId", "remoteId", "fillId"):
        spec.update(pattern=r"^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")
    if model in ("ReviewPreview", "ReviewFill") and name in ("filled", "quantity", "price", "fee"):
        # These new fields come from the normalized exact decimal, never from user input.
        spec.update(pattern=r"^(?!0$)(0|[1-9][0-9]{0,37})(\.[0-9]{0,17}[1-9])?$"
                    if name in ("quantity", "price") else r"^(0|[1-9][0-9]{0,37})(\.[0-9]{0,17}[1-9])?$",
                    maxLength=39)
    if model == "TradeAudit" and name == "eventId":
        spec.update(pattern=r"^T[1-9][0-9]{0,18}$", description="独立审计事件号。同一人使用同一关联编号的多次拒绝分别留存。")
    if model == "TradeAudit" and name in ("party", "subject"):
        spec.update(pattern=TRADE_SUBJECT)
    if model == "QuoteAdjustment" and name == "parentId":
        spec.update(pattern=r"^Q[1-9][0-9]{0,18}$", description="派生报价的原报价号。原档价取自改价当时保存的 PriorPrice。")
    if model == "QuoteAdjustment" and name == "pair":
        spec.update(pattern=r"^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$")
    if model == "QuoteAdjustment" and name in ("quantity", "priorPrice", "price"):
        spec.update(pattern=r"^(?!0$)(0|[1-9][0-9]{0,37})(\.[0-9]{0,17}[1-9])?$", maxLength=39)
    if model == "Balance" and name == "net":
        spec.update(pattern=r"^(?!-0(?:\.0+)?$)-?(?=[0-9.]{1,39}$)(0|[1-9][0-9]{0,37})(\.[0-9]{1,18})?$",
                    maxLength=40, description="已记账净头寸，银行、经纪商、交易所、托管资产、客户往来和保证金按账面符号各计一次。未知时返回 null。")
    if model == "Balance" and name == "custody":
        spec.update(description="钱包托管资产。未知时返回 null。")
    if model == "Balance" and name == "client":
        spec.update(description="客户往来，含机构客户与钱包客户，按账面符号。银行、交易所、经纪商、托管资产与客户往来之和减去保证金等于净头寸。")
    if model == "MovementPendingItem":
        if name == "pendingId":
            spec.update(pattern="^P-[0-9a-f]{32}$", description="核对号。用于定位一组待登记原件，不作为凭据或付款依据。")
        if name == "kind":
            spec["enum"] = ["RECEIPT", "DELIVERY", "DEPOSIT", "CAPITAL_IN", "CAPITAL_OUT", "TRANSFER", "TOP_UP", "EXCHANGE"]
        if name == "recordedAt":
            spec.update(format="date-time", pattern=STAMP, description="组内最晚导入时间，UTC 毫秒")
    if model == "MovementPendingLeg":
        if name == "occurredAt":
            spec.update(format="date-time", pattern=STAMP, description="该腿独立的发生时间，UTC 毫秒")
        if name == "legId":
            spec["enum"] = ["in", "out"]
        if name == "amount":
            spec.update(pattern=NUM.replace("^", "^-?"), description="转出为负，转入为正。金额为十进制文本。")
    if model == "Account" and name == "name":
        spec.update(minLength=1, maxLength=228)
    if model in ("RegisterMovement", "PreviewMovement", "MovementLeg", "MovementBroker") and name in ("proof", "source", "reason", "memo"):
        spec.update(pattern="^(?!.*[0-9]{8}).*$", description="仅使用脱敏别名和已脱敏说明")
    if model == "RegisterMovement" and name == "snapshot":
        spec.update(pattern="^[0-9a-f]{64}$")
    if name == "number" and model in ("Bank", "Disclosure"):
        spec.update(pattern="^[0-9]{8,34}$", description="仅当前授权流程可见，禁止缓存或记录原号")
    if model in WRITE:
        if name in ("operationId", "party", "principal", "eventId", "findingId", "obligationId", "journalId"):
            spec["pattern"] = ID
            if name == "party" and model in ("PreviewMovement", "RegisterMovement"):
                spec["pattern"] = "^(" + ID[1:-1] + ")?$"
        if name in ("expectedVersion", "policyVersion", "cashVersion"):
            create = model in ("BankEntry", "DictionaryChange", "AccountChange", "ExternalChange", "RecipientChange", "PolicyProposal")
            spec["pattern"] = "^(0|[1-9][0-9]*)$" if create else "^[1-9][0-9]*$"
        if name == "reason":
            spec.update(minLength=1, maxLength=120)
        if model == "RecoveryDecision" and name == "expectedVersion":
            spec["description"] = "作决定时页面所见的 WalletRecovery.revision。驳回也要带，但不据此拒绝"
        if model == "RecoveryDecision" and name == "reason":
            spec.update(maxLength=500, description="内部理由，两人都必填。不进回执与日志")
        if model == "WalletDecision":
            spec.update({
                "version": {"pattern": "^[1-9][0-9]*$"},
                "pairId": {"pattern": "^(" + ID[1:-1] + ")?$", "description": "答复哪一张两人复核单。留空即发起新单"},
                "reasonCode": {"pattern": "^([A-Z][A-Z0-9_]{0,47})?$", "description": "通过必须留空，其余动作必填"},
                "checklistVersion": {"pattern": "^([1-9][0-9]*)?$", "description": "只用于通过，填详情给出的清单版本。其余动作留空"},
                "reference": {"pattern": ID, "description": "依据编号，不填自由文本"},
                "customerReason": {"maxLength": 500, "description": "只用于拒绝，客户可见"},
                "note": {"maxLength": 2000, "description": "内部备注，加密保存。两人复核的双方必填。不进回执与日志"},
            }.get(name, {}))
        if model in ("FieldView", "PaperView"):
            spec.update({
                "version": {"pattern": "^[1-9][0-9]*$" if model == "FieldView" else "^([1-9][0-9]*)?$"},
                "applicationId": {"pattern": ID if model == "FieldView" else "^(" + ID[1:-1] + ")?$"},
                "recoveryId": {"pattern": "^(" + ID[1:-1] + ")?$", "description": "恢复申请编号。与 applicationId、version 二选一，另一组留空"},
                "ownerId": {"pattern": "^(" + ID[1:-1] + ")?$", "description": "受益所有人编号，只用于企业申请的个人栏目"},
                "attachmentId": {"pattern": ID},
                "section": {"pattern": "^[A-Z]{1,40}$", "description": "详情里该字段的 section。NOTES 为内部备注与已有结果的两人单理由，此时 ownerId 留空"},
                "page": {"pattern": "^([1-9][0-9]{0,2}|1000)$", "description": "从 1 起的页码"},
                "reference": {"pattern": ID, "description": "工单或案件编号，不填自由文本"},
            }.get(name, {}))
        if model == "HedgeResume" and name == "filled":
            spec.update(pattern=NUM, description="查得的累计成交量，未成交填 0。与服务端当前值不同即拒绝")
        if name == "amount":
            spec.update(pattern=NUM, description="精确十进制正数，最多 38 位有效数和 18 位小数，另受币种精度约束")
        if model == "BankEntry" and name == "amount":
            spec.update(pattern=NUM.replace("^", "^-?"), description="银行观测净余额，允许负数，拒绝负零")
        if model in ("Verification", "BankEntry") and name in ("reason", "proof"):
            spec.update(pattern="^(?!.*[0-9]{8}).+$", description="仅接受脱敏引用及理由，禁止写入银行原号")
        if name == "resourceId":
            spec["pattern"] = "^[A-Z_]+-[0-9a-f]{24}$"
    return spec


def structures(filename):
    raw = (SRC / filename).read_text()
    return dict(re.findall(r"^type (\w+) struct \{\n(.*?)^\}", raw, re.M | re.S))


def board_models():
    definitions = structures("app/policyboard/model.go")
    commands = structures("app/policyboard/command.go")
    checks = structures("app/checkup/model.go")
    shared = {x: checks[x] for x in ("Location", "Guide", "Step")}
    shared.update({x: commands[x] for x in ("Halt", "Resume", "Restore")})
    shared["RuleChange"] = commands["Change"]
    shared["InspectionFinding"] = checks["Finding"]
    shared["CheckupReport"] = checks["Report"].replace("[]Finding", "[]InspectionFinding")
    shared["BoardLeg"] = definitions["Leg"]
    for model, name in (("Rule", "Rule"), ("Pair", "ActivePair"), ("Venue", "Venue")):
        shared[name] = definitions[model].replace("[]Leg", "[]BoardLeg")
        shared[name + "Page"] = re.sub(r"\bany\b", "[]" + name, definitions["Page"])
    return shared


def movement_models():
    raw = structures("app/movements/model.go")
    names = ("Leg", "Fee", "Broker", "View", "Current", "Preview", "Page", "Item", "PendingLeg", "PendingItem", "PendingPage")
    def expand(body):
        for name in names:
            body = re.sub(r"(\s)(\*|\[\])?" + name + r"(?=\s+`json:)", r"\1\2Movement" + name, body)
        return body.replace("[]books.Entry", "[]BookEntry")
    out = {"Movement" + name: expand(raw[name]) for name in names}
    out["RegisterMovement"] = expand(raw["Command"]).replace("snapshot,omitempty", "snapshot")
    out["PreviewMovement"] = "\n".join(line for line in out["RegisterMovement"].splitlines() if 'json:"snapshot"' not in line)
    return out


def finance_models():
    books = structures("app/books/model.go")
    board = structures("app/reconboard/model.go")
    out = {"BookEntry": books["Entry"], "Link": books["Link"], "BookBalance": books["Balance"]}
    out["BalancePage"] = books["BalancePage"].replace("[]Balance", "[]BookBalance")
    out["BookJournal"] = books["Journal"].replace("[]Entry", "[]BookEntry")
    out["JournalPage"] = books["JournalPage"].replace("[]Journal", "[]BookJournal")
    out.update({x: board[x] for x in ("BankEntry", "Verification", "Resolution")})
    out["ReconSummary"] = board["Summary"]
    out["ReconLine"] = board["Line"]
    out["ReconPage"] = board["Page"].replace("[]Summary", "[]ReconSummary").replace("[]Line", "[]ReconLine")
    return out


def schemas():
    blocks = {}
    for path in sorted(DTO.glob("*.go")):
        if not path.name.endswith("_test.go"):
            blocks.update(re.findall(r"^type (\w+) struct \{\n(.*?)^\}", path.read_text(), re.M | re.S))
    for internal in ("PaperLook", "PaperPage"):
        del blocks[internal]  # The page is a picture, see picture().
    directory = (SRC / "app/registry/model.go").read_text().split("// Movement is", 1)[0]
    shared = dict(re.findall(r"^type (\w+) struct \{\n(.*?)^\}", directory, re.M | re.S))
    for internal in ("Query", "Result"):
        del shared[internal]
    page = shared.pop("Page")
    for item in ("Dictionary", "External", "Recipient", "Account"):
        shared[item + "Page"] = re.sub(r"\bany\b", "[]" + item, page)
    shared["ExternalAccount"] = shared.pop("External")
    shared["ExternalPage"] = shared["ExternalPage"].replace("[]External", "[]ExternalAccount")
    board = board_models()
    require(not board.keys() & shared.keys(), "ambiguous board model")
    shared.update(board)
    financial = finance_models()
    require(not financial.keys() & shared.keys(), "ambiguous financial model")
    shared.update(financial)
    payments = movement_models()
    require(not payments.keys() & shared.keys(), "ambiguous movement model")
    shared.update(payments)
    require(not blocks.keys() & shared.keys(), "ambiguous model name")
    blocks.update(shared)
    result = {**approved_models(), **policy_models()}
    require(not result.keys() & blocks.keys(), "duplicate policy model")

    def build(model):
        if model in result:
            return result[model]
        fields, required = {}, []
        for line in blocks[model].splitlines():
            if line.strip() in ("Summary", "Edit", "Dimensions", "State", "Location"):
                parent = build(line.strip())
                fields.update(parent["properties"])
                required.extend(parent["required"])
                continue
            m = re.fullmatch(r'\s*\w+\s+(\S+)\s+`json:"([^",]+)(,omitempty|,omitzero)?"`', line)
            require(m, "Unclassified field in " + model + ": " + line)
            go, name, optional = m.groups()
            if name == "-":
                continue
            if not optional or model == "Receipt" and name in ("status", "audit"):
                required.append(name)
            item = field_type(model, name, go.lstrip("*"))
            if model == "BookJournal" and name == "links":
                item.update(maxItems=50, uniqueItems=True, description="按 type、reference、party 去重排序。列表及详情默认返回首段。")
            if model == "Source" and name == "account":
                item.update(description="已授权的收付来源账户别名。当前履约明细和新核销必有，旧回执可以缺省。不能按输入指定。")
            if model == "Batch" and name == "summaryOnly":
                item.update(const=True, description="仅限穿透查询中的批次摘要，来源和差异明细从对应批次分页获取。")
            if model == "Obligation" and name == "reviewReason":
                item.update(description="仅待复核有原因。补核销不得解除复核或重复交付，旧回执可缺原因与截止时间。")
            if model == "Obligation" and name == "allocationOnly":
                item.update(const=True, description="仅操作回执可有。只含本次核销，nextCursor 为空。旧回执若未保存所选来源则 sources 为空，余额请重查。")
            if go.startswith("*") and not optional:
                item = {"anyOf": [item, {"type": "null"}]}
            fields[name] = item
        if model == "Failure":
            fields["requestId"] = {"type": "string"}
            required = ["code", "requestId"]
        result[model] = {"type": "object", "additionalProperties": False,
                         "properties": fields, "required": required}
        if model == "Source":
            fields["purpose"].update(description="已核验原始用途。许可抵付的客户预存与普通收款均为 IN，不能凭方向互换。旧核销回执可能缺失。")
            result[model]["dependentSchemas"] = {
                "purpose": {"oneOf": [
                    {"required": ["purpose", "direction"], "properties": {
                        "purpose": {"type": "string", "enum": ["RECEIPT", "DEPOSIT"]}, "direction": {"const": "IN"}}},
                    {"required": ["purpose", "direction"], "properties": {
                        "purpose": {"const": "DELIVERY"}, "direction": {"const": "OUT"}}},
                ]}
            }
        if model == "Deposit":
            # The three derived figures are reported together. An unrepresentable
            # breakdown never erases the net principal, raw lots, or revisions.
            derived = ("verified", "withdrawal", "offset")
            for key in derived:
                fields[key]["anyOf"][0].update(
                    pattern=r"^(?:0|[1-9][0-9]{0,37}|(?=[0-9.]{3,39}$)(?:0|[1-9][0-9]*)\.[0-9]{1,18})$",
                    maxLength=39)
                fields[key]["description"] = "任一折算分项超出 38 位时，verified、withdrawal 和 offset 同时为 null。合格本金及原币金额仍有效。"
            result[model]["dependentSchemas"] = {"verified": {"oneOf": [
                {"required": list(derived), "properties": {k: {"type": "string"} for k in derived}},
                {"required": [*derived, "count"], "properties": {
                    **{k: {"type": "null"} for k in derived},
                    "count": {"type": "string", "pattern": "^[1-9][0-9]*$"}}},
            ]}}
            fields["count"].update(pattern=r"^(?:0|[1-9][0-9]{0,17})$", description="本次折算依据的全部未冲正入账笔数，含被冻结和已抵付的原始入账。")
            fields["proof"].update(description="仅授权且恰好一笔时附凭证。多笔时为空，不能用单张凭证核实合计。")
            fields["items"].update(minItems=1, maxItems=100, description="本页原币明细。无入账、缺收付读取权限或无全部账户范围时省略。")
            fields["nextCursor"].update(minLength=1, maxLength=512)
            result[model].update({
                "dependentRequired": {"nextCursor": ["items"]},
                "if": {"properties": {"count": {"const": "1"}}},
                "then": {"not": {"required": ["nextCursor"]}},
                "else": {"properties": {"proof": {"const": ""}}},
            })
        if model == "DepositLot":
            fields["journal"].update(pattern="^J-[1-9][0-9]{0,18}$")
            fields["amount"].update(description="本笔原币入账额。paid 为已抵付，frozen 为冻结，三者均按原币显示。")
        if model == "LogEntry":
            fields["trade"]["description"] = ("仅在 trading 返回。QUOTE_ADJUSTED 使用 resourceId 表示派生报价号、reason 表示改价原因，"
                "改价原因含疑似长数字时整条备注隐藏。SUCCESS 仅表示已生成报价。REJECT_* 按原事件展示，resourceId 可能是请求号、报价号或客户单号，不推断为成交。")
            result[model].update({"if": {"properties": {"section": {"const": "trading"}}},
                                  "then": {"required": ["trade"]}, "else": {"not": {"required": ["trade"]}}})
        if model in ("ActivePair", "BoardLeg"):
            fields["bookInvalid"].update(const=True, description="启用场所的盘口损坏，可能导致整笔报价失败。正常时省略。")
            result[model]["dependentSchemas"] = {
                "bookInvalid": {"required": ["blocked"], "properties": {"blocked": {"const": True}}}
            }
        if model == "ReconLine":
            fields["orderKind"].update(enum=["SPOT", "FX"], description="只读的已核实派发类型。旧件、缺权限或无可证来源时省略。不可据币对或编号自行推断。")
            reference = {"type": "string", "pattern": r"^(?:[A-Za-z0-9][A-Za-z0-9_./:-]{0,127})?$"}
            other = {"type": "string", "pattern": r"^(?!(?:REMOTE_ID|ORDER_ID)$)[\s\S]*$"}
            result[model]["dependentSchemas"] = {
                # Venue identifiers are compared as opaque strings on both sides.
                # NO_OBLIGATION and decimal-looking values are legal identifiers.
                "field": {"oneOf": [
                    {"required": ["field", "code", "layer", "expected", "observed", "difference"], "properties": {
                        "field": {"type": "string", "enum": ["REMOTE_ID", "ORDER_ID"]},
                        "code": {"const": "RECON-02"}, "layer": {"const": "ORDER"},
                        "expected": reference, "observed": reference, "difference": {"const": None},
                    }},
                    {"required": ["field", "code", "layer", "expected", "observed", "difference"], "properties": {
                        "field": {"const": "REMOTE_ID"}, "code": {"const": "RECON-02"}, "layer": {"const": "ORDER"},
                        "expected": {"const": "[UNCONFIRMED]"}, "observed": reference, "difference": {"const": None},
                    }},
                    {"required": ["field", "expected"], "properties": {
                        "field": other,
                        "expected": {"type": "string", "pattern": r"^(?!NO_OBLIGATION$)[\s\S]*$"},
                    }},
                ]},
                "orderKind": {"required": ["code", "layer", "reason", "reference"], "properties": {
                    "code": {"const": "RECON-02"}, "layer": {"const": "ORDER"},
                    "reason": {"type": "string", "pattern": r"^(?!MISSING_INTERNAL$).*$"},
                    "reference": {"type": "string", "pattern": r"^H[1-9][0-9]{0,18}(?:/F[1-9][0-9]{0,18})?$"},
                }},
            }
            # A missing obligation is an observation, never a request ID.
            # The literal question mark is reserved for one local finding.
            result[model].update({
                "if": {"properties": {"observed": {"const": "NO_OBLIGATION"}, "field": other}},
                "then": {"properties": {
                    "reference": {"type": "string", "pattern": r"^B[1-9][0-9]{0,18}/H[1-9][0-9]{0,18}/S\?$"},
                    "code": {"const": "SETTLE-04"}, "layer": {"const": "SETTLEMENT"},
                    "field": {"const": "HOLD"}, "state": {"const": "DIFFERENCE"},
                    "severity": {"const": "RED"}, "reason": {"const": "DIFFERENCE"},
                    "difference": {"const": None},
                }},
                "else": {"properties": {"reference": reference}},
            })
        if model == "RuleHistory":
            result[model].update({
                "if": {"properties": {"status": {"const": "RECORDED"}}},
                "then": {"required": ["detail"]},
                # PAIR_SETUP never existed before detailed snapshots.
                "else": {"not": {"required": ["detail"]},
                         "properties": {"audit": projection(resourceId=OTHER_PROFILE)}},
                "dependentSchemas": {"detail": {"oneOf": [
                    projection(audit=projection(resourceId=SETUP_KEY, section={"const": "pairs"},
                                                kind={"const": "RULE_MANAGE"}, currency={"const": "模板"},
                                                oldValue={"const": "UNCONFIGURED"}, newValue=SETUP_ALIAS),
                               detail=projection(kind={"const": "PAIR_SETUP"})),
                    *(projection(audit=projection(resourceId={"type": "string", "pattern": "^" + k + r"-[0-9a-f]{24}$"}),
                                 detail=projection(kind={"const": k})) for k in ("RATING", "QUOTE_TEMPLATE", "SCHEDULE")),
                ]}},
            })
        if model == "RuleChange":
            result[model].update({
                "if": {"properties": {"resourceId": {"type": "string", "pattern": PROFILE_KEY}}},
                "then": {"required": ["detailFingerprint"]},
                "else": {"not": {"required": ["detailFingerprint"]}},
                "dependentSchemas": {"detailFingerprint": {"oneOf": [
                    projection(resourceId=OTHER_PROFILE),
                    projection(resourceId=SETUP_KEY, oldValue={"const": "UNCONFIGURED"}, value=SETUP_ALIAS),
                ]}},
            })
        if model == "Rule":
            result[model].update({
                "if": {"properties": {"kind": {"const": "PAIR_SETUP"}}},
                "then": projection(resourceId=SETUP_KEY, value={"const": "UNCONFIGURED"}, section={"const": "pairs"},
                                   options={"type": "array", "minItems": 1, "maxItems": 16, "uniqueItems": True, "items": SETUP_ALIAS}),
                "else": {"properties": {"resourceId": {"type": "string", "pattern": r"^(?!PAIR_SETUP-).*$"}}},
            })
            result[model]["dependentSchemas"] = {
                "detail": {"oneOf": [
                    {"required": ["kind", "detail"], "properties": {"kind": {"const": k}, "detail": ref(v)}}
                    for k, v in (("RATING", "RatingDetail"), ("QUOTE_TEMPLATE", "TemplateDetail"), ("SCHEDULE", "ScheduleDetail"),
                                 ("PAIR_SETUP", "PairSetupDetail"))
                ]},
            }
        if model == "TracePage":
            result[model]["description"] = (
                "超长成交链才有。按腿、外单及各单成交顺序，每笔成交占一行，无成交的外单占一行。随后按分录对、凭证各一行。"
                "每页携带订单和各腿表头，跨页外单重复表头。offset 从零开始，take 为本页事实数，total 为整链事实数。"
                "同一查询编号、操作者、授权版本和完整事实共用一个 snapshot。首页到末页收齐后才可展示。末页 nextCursor 为空。")
        if model == "Trace":
            # Refine the normal Batch schema, which already checks every
            # other field. A page can carry only null or a compact summary.
            summary = {
                "required": ["summaryOnly", "findings", "cursors"],
                "properties": {
                    "summaryOnly": {"type": "boolean", "const": True},
                    "findings": {"type": "array", "items": ref("Finding"), "maxItems": 0},
                    "cursors": {"type": "array", "items": ref("Cursor"), "maxItems": 0},
                },
            }
            result[model]["dependentSchemas"] = {"page": {
                "required": ["batch"],
                "properties": {"batch": {"anyOf": [{"type": "null"}, summary]}},
            }}
        if model == "ReviewPage":
            result[model].update({
                "description": "仅超长核查响应附带。按相同 offset、take 分别读取两侧数组。汇总值覆盖整单，全部加载并校验后才能确认。末页游标为空。",
                "if": {"properties": {"source": {"const": "LIVE"}}},
                "then": {"properties": {"nextCursor": review_cursor("L", True)}},
                "else": {"properties": {"nextCursor": review_cursor("R", True)}},
            })
        if model == "ReviewCase":
            # Only immutable receipts issued before previews existed may omit both.
            pair = {"clientId", "preview"}
            newer = pair | {"resume"}
            require(pair <= set(required), "current review must identify the order and pending report")
            result["LegacyReviewCase"] = {
                "type": "object", "additionalProperties": False,
                "description": "仅限未保存原始客户单号和待核快照的历史回执。两项同时缺省。",
                "properties": {k: v for k, v in fields.items() if k not in newer},
                "required": [k for k in required if k not in pair],
            }
            result[model].update({
                "description": "fills 为已入账成交。preview 为本版最新独立核查的完整场所回报，可能与已入账成交冲突。确认前须逐笔核对。",
                "if": {"properties": {"proof": {"const": ""}}},
                "then": {"properties": {"preview": {"type": "null"}, "checkedAt": {"type": "null"}}},
                "else": {"properties": {"preview": ref("ReviewPreview"), "checkedAt": {"type": "string"}}},
            })
            # A replay is archived even when all new preview fields exist.
            result["ArchivedReviewCase"] = {**result[model], "dependentSchemas": review_origin("RECEIPT")}
            result["LegacyReviewCase"]["dependentSchemas"] = review_origin("RECEIPT")
            result[model]["dependentSchemas"] = review_origin("LIVE")
        if model == "ReviewFill":
            result[model].update({
                "if": {"properties": {"fee": {"const": "0"}}},
                "then": {"properties": {"feeAsset": {"const": ""}}},
                "else": {"properties": {"feeAsset": {"type": "string", "pattern": "^[A-Z][A-Z0-9]{1,11}$"}}},
            })
        if model in ("WalletPolicy", "WalletProposal", "PolicyProposal"):
            written = {"WITHDRAW_LIMITS": "WalletLimitContent", "WITHDRAW_FEES": "WalletFeeContent", "WALLET_CONTROL": "WalletControlContent", "RECON_LIMITS": "WalletReconContent"}
            nothing = [{"type": "null"}] if model == "WalletPolicy" else []
            result[model]["dependentSchemas"] = {"kind": {"oneOf": [{"required": ["kind", "key", "content"], "properties": {
                "kind": {"const": kind}, "key": {"type": "string", "enum": keys}, "content": {"anyOf": [ref(written[kind]), *nothing]}}} for kind, keys in POLICY.items()]}}
        if model == "BookJournal":
            result[model]["dependentRequired"] = {"nextLinkCursor": ["linkCount"]}
        return result[model]

    for name in sorted(blocks.keys() - {"Operator", "Request", "Query", "Signal", "sample", "Signals", "ChannelCheck"}):
        build(name)
    # Preserve historical receipts without an alias or purpose. A current
    # settlement source must identify both before the operator can post.
    source = result["Source"]
    result["CurrentSource"] = {**source, "required": [*source["required"], "account", "purpose"]}
    # Before deadlines were exposed, REVIEW could be archived without
    # a reason. The pair must be consistent in every new snapshot.
    obligation = result["Obligation"]
    obligation.update({
        "if": {"required": ["dueAt"], "properties": {"state": {"const": "REVIEW"}}},
        "then": {"required": ["reviewReason"]},
        "else": {"not": {"required": ["reviewReason"]}},
    })
    result["ArchivedObligation"] = obligation
    live = {k: v for k, v in obligation["properties"].items() if k != "allocationOnly"}
    result["Obligation"] = {**obligation, "required": [*obligation["required"], "dueAt"],
        "properties": {**live, "sources": {"type": "array", "items": ref("CurrentSource")}}}
    return result


def picture():
    return {"description": "这一页的图像，带查看人、时间与操作编号的水印。同一操作编号再次提交不再给图，改答 JSON 回执",
            "headers": {
                "X-Page-Count": {"required": True, "description": "文件总页数", "schema": {"type": "integer", "minimum": 1}},
                "X-Page-Plain": {"required": True, "description": "整页几乎同色，内容可能没有画出来，审核人须要求重交或另行核对", "schema": {"type": "boolean"}},
                "X-Page-Expires": {"required": True, "description": "页面须在此刻前清除图像", "schema": {"type": "string", "format": "date-time", "pattern": STAMP}}},
            "content": {"image/png": {}, "application/json": {"schema": ref("Receipt")}}}


def content(model, desc):
    return {"description": desc, "content": {"application/json": {"schema": ref(model)}}}


def routes():
    source = ROUTER.read_text().split("var consoleRoutes = []opsRoute{", 1)[1].split("\n}", 1)[0]
    paths, known = {}, set()
    for row in source.strip().splitlines():
        method, path, kind, params, body, response = json.loads("[" + row.strip()[1:-2] + "]")
        require(path.startswith("/ops/v1/") and method in ("GET", "POST"), "wrong listener")
        target = re.sub(r":(\w+)", r"{\1}", path)
        actions = paths.setdefault(target, {})
        require(method.lower() not in actions, "duplicate route " + method + " " + path)
        writing = method == "POST"
        require((bool(body), bool(kind)) == (writing, not writing), "route has multiple targets")
        title, grant = WRITE[body] if writing else READ[response]
        op_id = ("submit" + body) if writing else ("read" + response)
        if kind == "traces" and target == "/ops/v1/traces":
            op_id = "readTraceByReference"
            title = "按完整关联编号查成交链"
        known.add(op_id)
        parameters = []
        for name in re.findall(r":(\w+)", path):
            pattern = ID if kind != "traces" else "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"
            parameters.append({"name": name, "in": "path", "required": True, "schema": {"type": "string", "pattern": pattern}})
        for arg in params.split():
            name = arg.rstrip("!")
            prop = {"type": "string", "pattern": ID}
            if name == "limit":
                prop = {"type": "integer", "minimum": 1, "maximum": 200 if kind in ("balances", "journals", "movements", "pending-movements") else 100, "default": 50}
            elif name == "resourceId" and kind == "rule-history":
                prop = {"type": "string", "pattern": PROFILE_KEY}
            elif name == "cursor" and kind in ("review", "operations"):
                prop = review_cursor("L" if kind == "review" else "R")
                prop["description"] = ("当前外单核查的后续页。" if kind == "review" else "仅用于原操作号的外单核查回执后续页。") + "使用前页原游标，变更后从首页重读。"
            elif name == "cursor" and kind == "traces":
                prop = review_cursor("T")
                prop["description"] = "只接受同一成交链上一页的游标。续页冲突后按原编号从首页重读。"
            elif name == "cursor" and kind == "journal":
                prop = LINK_CURSOR
            elif name == "cursor":
                prop = {"type": "string", "minLength": 1, "maxLength": 512}
            elif name == "findingId":
                prop = {"type": "string", "pattern": "^D-[1-9][0-9]*-[1-9][0-9]*$"}
            elif name == "reference" and kind == "traces":
                prop = {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}$", "maxLength": 128,
                        "description": "完整业务编号。保留大小写和分隔符，作为单个查询参数传送。续页沿用同一编号。"}
            elif name in ("ledgerKey", "reference", "venue"):
                prop = {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"}
            elif name == "asset":
                prop = {"type": "string", "pattern": "^[A-Z][A-Z0-9]{1,11}(/[A-Z][A-Z0-9]{1,11})?$"}
            elif name in ("view", "tab", "layer", "referenceType"):
                prop = {"type": "string", "enum": {
                    "view": ["layer", "currency", "issues"], "tab": ["balances", "settlement", "fees"],
                    "layer": ["TRIAL", "TRADING", "EXTERNAL", "ORDER", "SETTLEMENT"],
                    "referenceType": ["JOURNAL", "ORDER", "CLIENT_ORDER", "HEDGE", "OPERATION"]}[name]}
            elif kind == "wallet-customers" and name in ("status", "kind"):
                prop = {"type": "string", "enum": WALLET["group"] if name == "status" else WALLET["kind"][1:]}
            elif kind == "wallet-recoveries" and name in ("status", "kind"):
                prop = {"type": "string", "enum": RECOVERY[name]}
            elif kind == "wallet-recoveries" and name == "search":
                prop = {"type": "string", "pattern": ID, "description": "UID 或申请编号，精确匹配。"}
            elif kind == "wallet-customers" and name == "search":
                prop = {"type": "string", "pattern": ID, "description": "UID 或申请号，精确匹配。姓名与邮箱加密保存，不能搜索。"}
            elif kind == "wallet-proposals" and name in ("status", "kind", "key"):
                prop = {"type": "string", "enum": {"status": PROPOSAL, "kind": list(POLICY), "key": sum(POLICY.values(), [])}[name]}
                if name != "status":
                    prop["description"] = "kind 与 key 须同时给出，或都不给。"
            elif name == "version":
                prop = {"type": "string", "pattern": "^[1-9][0-9]*$"}
            elif name == "status":
                prop = {"type": "string", "enum": ["ACTIVE", "DISABLED"]}
            elif name == "ownerKind":
                prop = {"type": "string", "enum": ["CUSTOMER", "OWN"]}
            elif name == "search":
                prop = {"type": "string", "minLength": 1, "maxLength": 120}
            elif name in ("id", "subaccount"):
                prop = {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"}
            elif name == "scope":
                prop = {"type": "string", "enum": ["operations", "configuration", "trading"]}
            elif kind == "audit-log" and name == "party":
                prop.update(pattern=TRADE_SUBJECT, description="仅 trading 支持。按目标机构编号精确匹配，兼容含点号、冒号的历史机构。")
            elif kind == "audit-log" and name == "actor":
                prop.update(pattern=TRADE_SUBJECT, description="按操作者匹配。仅交易审计兼容含点号、冒号的历史操作者。")
            elif kind == "audit-log" and name == "action":
                prop.update(pattern=r"^(?:[A-Za-z0-9][A-Za-z0-9_-]{0,63}|REJECT_[A-Z][A-Z0-9_]{0,63})$",
                            description="交易审计仅接受 QUOTE_ADJUSTED 或准确的 REJECT_* 事件码。")
            elif name in ("from", "until"):
                prop = {"type": "string", "format": "date-time", "pattern": STAMP}
            elif name == "resourceId":
                prop = {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"}
                if kind == "audit-log":
                    # A wallet policy is KIND:KEY, and the key of a fee has a part of its own.
                    prop["pattern"] = "^(?:[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}|[A-Z][A-Z_]{0,39}:[A-Z][A-Z0-9_]{0,31}/[A-Z][A-Z0-9_]{0,31})$"
                    prop["description"] = "trading 仅接受普通订单编号，最长 64 位。可按原报价号、派生报价号或拒绝关联号查询。"
            elif name == "currency" and kind == "checkup":
                prop = {"type": "string", "enum": FIAT_CODES,
                        "description": "省略时检查现状。预演仅接受一个候选值，续页必须同币种。换版后从首页重新核对。"}
            elif name == "section" and kind == "checkup":
                prop = {"type": "string", "enum": ["RED", "YELLOW"]}
            elif name == "section" and kind == "rules":
                prop = {"type": "string", "enum": ["parties", "settings", "prices", "risk", "pairs", "venues"]}
            elif name == "section":
                prop = {"type": "string", "enum": ["parties", "settings", "prices", "risk", "pairs", "positions"]}
            parameters.append({"name": name, "in": "query", "required": arg.endswith("!"), "schema": prop})
        detail = "仅返回试算，不生成登记、凭证或申请回执" if body == "PreviewMovement" else "授权后返回已提交结果"
        replies = {"200": picture() if response == "PaperPage" else content(response, detail)}
        replies.update({status: {"$ref": "#/components/responses/Problem" + status} for status in ERRORS})
        op = {"operationId": op_id, "summary": title, "x-required-grant": grant,
              "parameters": parameters, "responses": replies}
        if body == "Allocation":
            op["description"] = ("已核验且仍有可分配额的收付款可在待复核状态补核销。新回执 current 含 dueAt，"
                                 "待复核必含 reviewReason。核销不等同复核放行，不发起交付。原申请重放沿用历史回执。")
        if kind == "traces":
            op["description"] = (
                "运营身份须有 RISK_READ、OPS_ALL_PARTIES 和 OPS_ALL_ACCOUNTS，范围限当前法人。"
                "外单、成交及其凭证需 EXTERNAL_READ。分录及收付款凭证需 CASH_READ，"
                "其中外单分录还需 EXTERNAL_READ。对账批次需 RECON_READ。"
                "反查与续页均按当前权限核验，未授权的明细不可用作检索依据。"
            )
        if writing:
            parameters.append({"name": "Origin", "in": "header", "required": True, "schema": {"type": "string", "format": "uri"}})
            op["requestBody"] = {"required": True, "content": {"application/json": {"schema": ref(body)}}}
        if body in ("FieldView", "PaperView"):
            op["description"] = ("每人每小时与每天的次数有上限，超过答 429 VIEW_LIMITED。先记录后显示，记录写不进去就不给内容。页面满 2 分钟须清除内容。"
                                 "同一操作编号再次提交只答回执，要再看须换新编号。")
        if body == "PaperView":
            op["description"] += ("429 PREVIEW_BUSY 表示正在转换另一页，稍后用新编号重试。409 DOCUMENT_UNAVAILABLE 为附件取不到或校验不符，"
                                  "409 PREVIEW_FAILED 为转换超时或中止，409 PREVIEW_UNAVAILABLE 为本机不能预览。422 DOCUMENT_ENCRYPTED、DOCUMENT_UNREADABLE、"
                                  "DOCUMENT_TOO_MANY_PAGES、DOCUMENT_TOO_LARGE 需请客户重交，422 NO_SUCH_PAGE 为页码超出。任何失败都不返回原件，也不计入看过。")
        if body == "CashEvent":
            op["deprecated"] = True
        actions[method.lower()] = op
    expected = {"read" + x for x in READ} | {"submit" + x for x in WRITE} | {"readTraceByReference"}
    require(known == expected and sum(map(len, paths.values())) == len(expected), "missing or duplicated operation")
    return paths


def validate(models, value, spec, path):
    if "$ref" in spec:
        validate(models, value, models[spec["$ref"].rsplit("/", 1)[1]], path)
        return
    if "oneOf" in spec or "anyOf" in spec:
        matches = 0
        for branch in spec.get("oneOf", spec.get("anyOf")):
            try:
                validate(models, value, branch, path)
                matches += 1
            except ValueError:
                pass
        require(matches == 1, "no unique schema " + path)
        return
    if spec.keys() == {"const"}:
        require(value == spec["const"], "constant " + path)
        return
    if "type" not in spec and "properties" in spec:
        require(isinstance(value, dict) and set(spec["required"]) <= value.keys(), "missing keys " + path)
        for key, field in spec["properties"].items():
            validate(models, value[key], field, path + "." + key)
        return
    tag = spec["type"]
    types = {"object": dict, "array": list, "string": str, "boolean": bool, "integer": int, "null": type(None)}
    require(type(value) is types[tag], "wrong type " + path)
    if "const" in spec:
        require(value == spec["const"], "constant " + path)
    if tag == "object":
        require(set(spec["required"]) <= value.keys() <= spec["properties"].keys(), "wrong keys " + path)
        if "if" in spec:
            try:
                require(set(spec["if"].get("required", [])) <= value.keys(), "conditional keys " + path)
                for k, rule in spec["if"]["properties"].items():
                    validate(models, value[k], rule, path + "." + k)
                branch = spec["then"]
            except ValueError:
                branch = spec["else"]
            require(set(branch.get("required", [])) <= value.keys(), "missing conditional field " + path)
            if "not" in branch:
                require(not set(branch["not"]["required"]) <= value.keys(), "forbidden field " + path)
            for k, rule in branch.get("properties", {}).items():
                validate(models, value[k], rule, path + "." + k)
        for field, child in spec.get("dependentSchemas", {}).items():
            if field in value:
                validate(models, value, child, path)
        for field, needed in spec.get("dependentRequired", {}).items():
            require(field not in value or set(needed) <= value.keys(), "dependent fields " + path)
        for name, v in value.items():
            validate(models, v, spec["properties"][name], path + "." + name)
    if tag == "array":
        require(spec.get("minItems", 0) <= len(value) <= spec.get("maxItems", len(value)), "array size " + path)
        if spec.get("uniqueItems"):
            require(len(value) == len({json.dumps(x, sort_keys=True) for x in value}), "duplicate items " + path)
        for entry in value:
            validate(models, entry, spec["items"], path + "[]")
    if tag == "integer":
        require(spec["minimum"] <= value <= spec["maximum"], "outside bounds " + path)
    if tag == "string":
        require(spec.get("minLength", 0) <= len(value) <= spec.get("maxLength", len(value)), "length " + path)
        if "pattern" in spec:
            require(re.fullmatch(spec["pattern"], value), "pattern " + path)
        if "enum" in spec:
            require(value in spec["enum"], "enum " + path)


def unique(pairs):
    require(len(pairs) == len(dict(pairs)), "duplicate key in example")
    return dict(pairs)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--write", action="store_true")
    args = parser.parse_args()
    models = schemas()
    examples = json.loads(FIXTURES.read_text(), object_pairs_hook=unique)
    for name in ("operations-new", "registry", "registry-commands", "board-commands", "policyboard", "finance-commands", "books", "journal-links", "reconboard"):
        more = json.loads(FIXTURES.with_name(name + ".json").read_text(), object_pairs_hook=unique)
        if name == "books":
            for csv in ("balancesExport", "feesExport", "settlementExport"):
                del more[csv]  # CSV digests compared by browser tests, not response bodies.
        require(not more.keys() & examples.keys(), "shadowed console example")
        examples.update(more)
    examples["missingObligation"] = json.loads(FIXTURES.with_name("missing-obligation.json").read_text(), object_pairs_hook=unique)
    examples["checkup"] = json.loads(FIXTURES.with_name("checkup.json").read_text(), object_pairs_hook=unique)
    history = json.loads(FIXTURES.with_name("funding-pages.json").read_text(), object_pairs_hook=unique)
    require(set(history) == {"pages", "cash", "receipt"}, "funding page fixtures")
    examples.update({f"history.{n}": body for n, body in enumerate(history.pop("pages"))})
    examples.update({"history." + name: body for name, body in history.items()})
    for prefix, fixture in (("literal", "recon-literal"), ("movement", "movements"), ("outbound", "payment-registry"),
                            ("batch", "reconciliation-pages"), ("approved", "rule-details"),
                            ("record", "rule-history"), ("setup", "pair-setup"), ("wallet", "wallet-review"), ("policy", "wallet-policy")):
        data = json.loads(FIXTURES.with_name(fixture + ".json").read_text(), object_pairs_hook=unique)
        examples.update({prefix + "." + k: v for k, v in data.items()})
    examples["movement.confirm"] = dict(examples["movement.receipt"], snapshot=examples["movement.receiptPreview"]["snapshot"])
    require(examples.keys() == MODELS.keys(), "browser fixture inventory changed")
    for key, model in MODELS.items():
        validate(models, examples[key], ref(model), key)
    spec = {
        "openapi": "3.1.1",
        "info": {"title": "LP-MM 内网运营接口", "version": "1.0.0",
                 "description": "仅在运营监听器使用。会话由独立登录服务建立。各项权限还须满足法人、主体与账户范围。提交结果未知时按原操作号查询。"},
        "paths": routes(),
        "security": [{"OpsSession": [], "CSRF": []}],
        "components": {
            "securitySchemes": {
                "OpsSession": {"type": "apiKey", "in": "cookie", "name": "__Host-lpmm-ops"},
                "CSRF": {"type": "apiKey", "in": "header", "name": "X-CSRF-Token"},
            },
            "responses": {"Problem" + code: content("Failure", desc) for code, desc in ERRORS.items()},
            "schemas": models,
        },
    }
    raw = json.dumps(spec, indent=2, ensure_ascii=False, sort_keys=True) + "\n"
    for name in re.findall(r'"\$ref": "#/components/schemas/(\w+)"', raw):
        require(name in models, "unknown model " + name)
    if args.write:
        TARGET.write_text(raw)
    require(TARGET.read_text() == raw, "Regenerate with python3 scripts/operations.py --write")
    count = sum(map(len, spec["paths"].values()))
    print(f"Operations contract | {count} routes | {len(models)} schemas | {len(examples)} browser examples")


if __name__ == "__main__":
    main()
