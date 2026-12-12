import type { Role } from "@lpmm/session/roles";
import { grouped, units } from "@lpmm/ui/Amount";

export const sections = {
  parties: "对手方管理",
  settings: "各项配置",
  prices: "价格梯",
  risk: "敞口",
  pairs: "币对管理",
  positions: "持仓管理",
} as const;
export type Section = keyof typeof sections;
export type Identity = Readonly<{
  principal: string;
  authorizationVersion: string;
  role: Role | null;
  write: readonly string[];
}>;
export type Rules =
  | { kind: "fixed" }
  | { kind: "number"; scale: 0 | 2; min: string; max: string }
  | { kind: "choice"; options: readonly { value: string; title: string }[] };
export type Resource = Readonly<{
  id: string;
  section: Section;
  name: string;
  field: string;
  value: string;
  unit: string;
  version: string;
  rules: Rules;
  disabled?: string;
  note: string;
  facts: readonly (readonly [string, string])[];
}>;
export type Amendment = Readonly<{
  operationId: string;
  resourceId: string;
  expectedVersion: string;
  value: string;
  reason: string;
}>;
export type RecordLine = Readonly<{
  section: Section;
  operationId: string;
  resourceId: string;
  label: string;
  oldValue: string;
  newValue: string;
  version: string;
  actor: string;
  effectiveAt: string;
  reason: string;
}>;
export type Catalogue = Readonly<{
  revision: string;
  asOf: string;
  items: readonly Resource[];
  audit: readonly RecordLine[];
}>;
export type Result =
  | { status: "saved" | "conflict"; current: Catalogue }
  | { status: "invalid" }
  | { status: "denied" };
export type Reply = { operationId: string; result: Result };
export interface ConfigGateway {
  save(change: Amendment): Promise<Reply>;
  lookup(operationId: string): Promise<Reply | undefined>;
}
export function display(row: Resource, value = row.value) {
  const rules = row.rules;
  if (rules.kind === "choice")
    return rules.options.find((option) => option.value === value)?.title ?? "未知选项";
  return [rules.kind === "number" ? grouped(value) : value, row.unit].join(" ").trim();
}
export function validate(row: Resource, value: string) {
  if (row.disabled) return row.disabled;
  const rules = row.rules;
  if (rules.kind === "fixed") return "该记录只供核查。";
  if (rules.kind === "choice") {
    if (!rules.options.some((entry) => entry.value === value)) return "所选值不在允许范围。";
    if (value === row.value) return "请修改当前值。";
  } else {
    const proposed = units(value, rules.scale);
    if (proposed === undefined) return `请输入不超过 ${rules.scale} 位小数的非负十进制数。`;
    if (proposed === units(row.value, rules.scale)) return "请修改当前值。";
    const low = units(rules.min, rules.scale),
      high = units(rules.max, rules.scale);
    if (low === undefined || high === undefined || proposed < low || proposed > high)
      return "超出允许范围，请核对配置。";
  }
  return undefined;
}
export function validReason(reason: string) {
  const trimmed = reason.trim();
  return trimmed.length > 0 && trimmed.length <= 120;
}
