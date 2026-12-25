import type {
  Content,
  KycStatus,
  RecoveryKind,
  RecoveryStatus,
  StatusGroup,
  WalletAction,
  WalletPair,
  WalletPaper,
} from "@lpmm/contracts/walletreview";

export const statuses: Record<KycStatus, string> = {
  UNSUBMITTED: "未提交",
  PENDING_INTERNAL: "待初审",
  APPROVED_INTERNAL: "初审通过，等待送核",
  REJECTED_INTERNAL: "初审未通过",
  PENDING_KYC_VENDOR: "身份核验中",
  APPROVED_KYC_VENDOR: "身份核验通过",
  REJECTED_KYC_VENDOR: "身份核验未通过",
  PENDING_VA_PROVIDER: "开户机构审核中",
  REJECTED_VA_PROVIDER: "开户机构审核未通过",
  VA_OPENED: "银行账户已开立",
  ALLOCATING_ADDRESSES: "正在分配地址",
  PROVISIONING_REVIEW: "开通待人工处理",
  ACTIVE: "已开通",
  SUSPENDED: "已暂停",
  CLOSED: "已终止",
  RENEWED: "资料已更新",
};
export const statusName = (value: string) => (statuses as Record<string, string>)[value] ?? value;
export const statusGroups: Record<StatusGroup, string> = {
  UNSUBMITTED: "未提交",
  PENDING: "审核中",
  APPROVED: "已通过",
  REJECTED: "未通过",
  OTHER: "暂停或终止",
};
export const applicants = { INDIVIDUAL: "个人", BUSINESS: "企业" };
export const contents: Record<Exclude<Content, "SHOWN">, string> = {
  NONE: "尚未提交资料。",
  LOCKED: "本机没有解密钥匙，看不到资料内容。请联系运维核对密钥配置。",
  UNREADABLE: "现有钥匙解不开这份资料，请联系运维核查。",
  UNKNOWN: "本机不认识这一版的字段表，不显示内容，以免漏看。请联系运维更新版本。",
};
export const actionNames: Record<WalletAction, string> = {
  APPROVE: "通过初审",
  REJECT: "拒绝申请",
  SUSPEND: "暂停账户",
  RESUME: "恢复账户",
  CLOSE: "终止开户",
  RETRY: "重新送核",
  RELEASE: "允许重新申请",
};
const effects: Record<WalletAction, string> = {
  APPROVE: "通过后进入身份核验。请逐项确认清单，附件须由您本人看完每一页。",
  REJECT: "客户会看到您填写的说明，并可修改资料后重新提交。",
  SUSPEND: "暂停后，客户不能使用资金功能。恢复须两人复核。",
  RESUME: "需要两位合规人员先后同意。第一位发起后，第二位须在七天内决定。",
  CLOSE: "终止后，这份申请不再继续开通。请先确认银行和身份核验没有未决请求。",
  RETRY: "用原编号重新送交身份核验，不会产生第二份申请。",
  RELEASE:
    "身份核验已作最终拒绝。解除后，客户可以重新提交。需要两位合规人员先后同意，第二位须在七天内决定。",
};
/** What a decision leads to. Before an account is active, suspending it stops the opening. */
export function effect(action: WalletAction, status: KycStatus) {
  return action === "SUSPEND" && status !== "ACTIVE"
    ? "暂停后，申请转为「开通待人工处理」，不再继续开通。该状态下目前只能终止开户，不能恢复。"
    : effects[action];
}
export const pairStates: Record<WalletPair["state"], string> = {
  PENDING: "等待第二位决定",
  APPROVED: "已同意",
  REJECTED: "未同意",
  EXPIRED: "已过期",
};
export const sources = {
  CUSTOMER: "客户",
  OPERATOR: "内部人员",
  KYC_VENDOR: "身份核验机构",
  VA_PROVIDER: "开户机构",
  SYSTEM: "系统",
};
export const paperStates: Record<WalletPaper["state"], string> = {
  QUARANTINED: "安全检测中",
  CLEAN: "检测通过",
  REJECTED: "未通过安全检测",
  PURGED: "已按保留期限删除",
};
export const stepStates = {
  PENDING: "等待处理",
  SENDING: "正在发送",
  UNKNOWN: "结果未知，正在按原编号查询",
  DONE: "已完成",
  FAILED: "失败",
};
export const channelStates = {
  ONLINE: "正常",
  DEGRADED: "不稳定",
  DISCONNECTED: "已断开",
  UNKNOWN: "尚未检测",
};
export const recoveryKinds: Record<RecoveryKind, string> = {
  LOST_TOTP: "更换身份验证器",
  LOST_FUND_PASSWORD: "重设资金密码",
};
export const recoveryStates: Record<RecoveryStatus, string> = {
  PENDING_REVIEW: "待复核",
  APPROVED: "已通过",
  REJECTED: "已拒绝",
  EXPIRED: "已过期",
  SUPERSEDED: "已被后来的变更取代",
};
export const accountStates = {
  "": "尚未开户",
  PROVISIONING: "开通中",
  ACTIVE: "正常",
  SUSPENDED: "已暂停",
};
const users: Record<string, string> = { ACTIVE: "正常", DISABLED: "已停用" };
export const userState = (value: string) => users[value] ?? value;
/** Who did it. An expiry has nobody. */
export const person = (value: string) => (value.startsWith("system:") ? "系统" : value);

export const sections: Record<string, string> = {
  "": "基本资料",
  NAME: "姓名与出生信息",
  CONTACT: "联系方式",
  ADDRESS: "居住地址",
  DOCUMENT: "证件号码",
  FUNDS: "职业与财富来源",
  EXPOSURE: "公众人物与受限地区关联",
  REGISTRATION: "公司注册号",
  PRINCIPAL: "负责人",
  SUBMITTER: "填表人",
  OWNER: "身份信息",
};
export const fields: Record<string, string> = {
  firstName: "名字",
  middleName: "中间名",
  lastName: "姓氏",
  nativeLanguageEnglish: "母语是否为英语",
  nativeName: "中文名或母语姓名",
  phone: "手机号",
  email: "邮箱",
  street: "街道地址",
  city: "城市",
  state: "州/省",
  postalCode: "邮编",
  residenceCountry: "居住国家或地区",
  nationality: "国籍",
  idIssuingCountry: "证件签发国家或地区",
  gender: "性别",
  birthDate: "出生日期",
  passportNumber: "护照号码",
  chinaIdNumber: "中国居民身份证号",
  ssn: "社会安全号码",
  profile: "个人简介与职业经历",
  wealthSource: "主要收入与财富来源",
  politicallyExposed: "本人或关系密切的人是否为公众人物",
  restrictedCountryTies: "是否与受限国家或地区有关联",
  declaration: "声明",
  companyName: "公司全称",
  companyNativeName: "公司母语全称",
  registrationCountry: "注册国家或地区",
  registrationState: "注册州",
  registrationDate: "注册日期",
  registrationNumber: "注册号或组织机构代码",
  operatingCountry: "实际营业国家或地区",
  operatingStreet: "营业地址（街道）",
  operatingCity: "营业地址（城市）",
  operatingState: "营业地址（州/省）",
  website: "公司网站",
  principalName: "负责人姓名",
  principalTitle: "负责人职位",
  principalPhone: "负责人手机号",
  principalEmail: "负责人邮箱",
  ownersAboveThreshold: "是否有达到持股门槛的受益人",
  businessDescription: "公司业务说明",
  fundsSource: "交易资金或资产来源",
  accountPurpose: "开户主要用途",
  customerProfile: "客户群体",
  regulatoryAction: "是否受过监管调查或处罚",
  submitterName: "填表人姓名",
  submitterTitle: "填表人职位",
  name: "姓名",
  principal: "直接负责人",
  ownership: "是否达到持股门槛",
  control: "是否有实际控制权",
  percent: "持股比例",
  controlDescription: "控制关系说明",
  idType: "证件类型",
  idNumber: "证件号码",
};
export const slots: Record<string, string> = {
  passport: "护照资料页",
  chinaIdFront: "身份证正面",
  chinaIdBack: "身份证反面",
  wealthProof: "财富来源证明",
  addressProof: "居住地址证明",
  selfieWithNote: "手持证件照片",
  incorporation: "公司注册证书",
  governance: "公司治理文件",
  operatingAddressProof: "营业地址证明",
  companyWealthProof: "公司财富来源证明",
  amlPolicy: "反洗钱政策文件",
  ownershipChart: "所有权结构图",
  ownerId: "负责人或受益人身份证明",
  recoveryIdentity: "本次恢复提交的身份证明",
};
const media: Record<string, string> = {
  "image/jpeg": "JPEG",
  "image/png": "PNG",
  "application/pdf": "PDF",
};
export const mediaName = (value: string) => media[value] ?? value;

const answers: Record<string, string> = { true: "是", false: "否" };
const choices: Record<string, Record<string, string>> = {
  gender: { MALE: "男", FEMALE: "女", OTHER: "其他" },
  idType: { PASSPORT: "护照", NATIONAL_ID: "身份证", DRIVER_LICENSE: "驾驶证" },
  nativeLanguageEnglish: answers,
  politicallyExposed: answers,
  restrictedCountryTies: answers,
  declaration: { true: "已确认" },
  ownersAboveThreshold: answers,
  regulatoryAction: answers,
  principal: answers,
  ownership: answers,
  control: answers,
};
/** Only a question with fixed answers is translated. What somebody typed stays. */
export function answer(field: string, value: string) {
  return (choices[field]?.[value] ?? value) || "未填写";
}
