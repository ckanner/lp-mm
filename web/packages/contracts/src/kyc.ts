import { countries, kycFields } from "../gen/wallet_spec";
import type { ApplicantType } from "./wallet";

/**
 * Previews which answers and documents an application still needs, with the matrix that the
 * server uses. Only the answer of the server counts. Reports names of fields, never a value.
 */
export interface KycForm {
  readonly applicantType: string;
  readonly fields: Values;
  readonly owners: readonly KycFormOwner[];
  readonly documents: readonly KycDocument[];
}
export interface KycFormOwner {
  readonly ownerId: string;
  readonly fields: Values;
}
/** Serves one purpose, for the applicant or for one of the owners. */
export interface KycDocument {
  readonly slot: string;
  readonly ownerId?: string;
}

type Values = Readonly<Record<string, string>>;
interface Condition {
  readonly field?: string;
  readonly in?: readonly string[];
  readonly any?: readonly Condition[];
  readonly atLeast?: "ownershipThreshold";
}
type Need = boolean | Condition;
interface Section {
  readonly fields: readonly {
    readonly id: string;
    readonly type: string;
    readonly required: Need;
    readonly otherwise?: "optional";
    readonly typeWhen?: readonly { readonly when: Condition; readonly type: string }[];
  }[];
  readonly attachments: readonly { readonly slot: string; readonly required: Need }[];
}
interface Rule {
  readonly reports: string;
  readonly when?: Condition;
  readonly each?: Condition;
  readonly atLeastOne?: Condition;
  readonly none?: Condition;
}
interface Owners extends Section {
  readonly min: number;
  readonly max: number;
  readonly rules: readonly Rule[];
}
interface Kind {
  readonly max?: number;
  readonly pattern?: string;
  readonly algorithm?: keyof typeof algorithms;
  readonly notAfter?: "today";
  readonly values?: readonly string[];
}

// What a pattern cannot say. Each one runs after the pattern of its type.
const algorithms = {
  "iso3166-1-alpha2": (v: string) => (countries.codes as readonly string[]).includes(v),
  usStates: (v: string) => (kycFields.usStates as readonly string[]).includes(v),
  calendarDate: (v: string) => {
    const day = new Date(`${v}T00:00:00Z`);
    return !Number.isNaN(day.getTime()) && day.toISOString().startsWith(v);
  },
  gb11643Mod11_2: (v: string) => {
    const weights = [7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2];
    const sum = weights.reduce((total, weight, i) => total + weight * Number(v.charAt(i)), 0);
    return "10X98765432".charAt(sum % 11) === v.charAt(17);
  },
  ssnAssignedRange: (v: string) => !/^(000|666|9)|-00-|-0000$/.test(v),
};

// The assignments fail to compile when the matrix has a rule that is not known here.
const kinds: Readonly<Record<string, Kind>> = kycFields.types;
const nobody: Owners = { fields: [], attachments: [], min: 0, max: 0, rules: [] };
const parts: Readonly<Record<ApplicantType, { body: Section; own: Owners }>> = {
  INDIVIDUAL: { body: kycFields.individual, own: nobody },
  BUSINESS: { body: kycFields.business, own: kycFields.business.owners },
};
const blank = new RegExp(kycFields.blank, "u");
const ownerIds = new RegExp(kycFields.business.owners.idPattern, "u");
const share = new RegExp(kycFields.types.percent.pattern, "u");

const kindOf = (name: string) => kinds[name] as Kind;
const partsOf = (type: string) =>
  Object.hasOwn(parts, type) ? parts[type as ApplicantType] : undefined;
const answer = (values: Values, name = "") =>
  Object.hasOwn(values, name) ? (values[name] as string) : "";

/** Hundredths of a percentage, or less than nothing if it is none. */
function hundredths(percent: string): number {
  if (!share.test(percent)) return -1;
  const [whole, part = ""] = percent.split(".");
  return Number(`${whole}${part.padEnd(2, "0")}`);
}

function holds(c: Condition, values: Values): boolean {
  if (c.any) return c.any.some((part) => holds(part, values));
  const value = answer(values, c.field);
  if (c.atLeast) return hundredths(value) >= hundredths(kycFields[c.atLeast]);
  return c.in?.includes(value) === true;
}

/** Whether something must be there, and whether it must not. */
function needs(need: Need, values: Values) {
  if (typeof need === "boolean") return { must: need, never: false };
  const met = holds(need, values);
  return { must: met, never: !met };
}

function valid(kind: Kind, value: string, today: string): boolean {
  return (
    (kind.max === undefined || [...value].length <= kind.max) &&
    new RegExp(kind.pattern ?? "", "u").test(value) &&
    (kind.values === undefined || kind.values.includes(value)) &&
    (kind.algorithm === undefined || algorithms[kind.algorithm](value)) &&
    (kind.notAfter === undefined || value <= today)
  );
}

function answers(prefix: string, section: Section, values: Values, today: string): string[] {
  return section.fields
    .filter((field) => {
      const value = answer(values, field.id);
      const { must, never } = needs(field.required, values);
      if (blank.test(value)) return must;
      const special = field.typeWhen?.find((row) => holds(row.when, values));
      return (
        (never && field.otherwise === undefined) ||
        !valid(kindOf(special?.type ?? field.type), value, today)
      );
    })
    .map((field) => prefix + field.id);
}

function papers(
  prefix: string,
  section: Section,
  values: Values,
  all: readonly KycDocument[],
  owner = "",
): string[] {
  return section.attachments
    .filter(({ slot, required }) => {
      const n = all.filter((d) => d.slot === slot && (d.ownerId ?? "") === owner).length;
      const { must, never } = needs(required, values);
      return (must && n === 0) || (never && n > 0) || n > 1;
    })
    .map(({ slot }) => `${prefix}attachments.${slot}`);
}

function together(rules: readonly Rule[], form: KycForm): string[] {
  return rules.flatMap((rule) => {
    if (rule.when && !holds(rule.when, form.fields)) return [];
    const { each, atLeastOne, none } = rule;
    if (each)
      return form.owners
        .filter((o) => !holds(each, o.fields))
        .map((o) => `owners.${o.ownerId}.${rule.reports}`);
    const met = (c: Condition) => form.owners.some((o) => holds(c, o.fields));
    return (atLeastOne && !met(atLeastOne)) || (none && met(none)) ? [rule.reports] : [];
  });
}

/** The numbers appear in answers, so they are never anything but a UUID. */
const named = (owners: readonly KycFormOwner[]) =>
  owners.every((o) => ownerIds.test(o.ownerId)) &&
  new Set(owners.map((o) => o.ownerId)).size === owners.length;

/** Never repeats a name that it does not know. */
function loose(prefix: string, whole: string, section: Section, values: Values): string[] {
  const known = new Set(section.fields.map((field) => field.id));
  const long = section.fields.filter(
    ({ id, type }) =>
      [...answer(values, id)].length > (kindOf(type).max ?? kycFields.types.text.max),
  );
  return [
    ...(Object.keys(values).every((name) => known.has(name)) ? [] : [whole]),
    ...long.map((field) => prefix + field.id),
  ];
}

/** A draft may be incomplete. It has only known fields, none too long, and distinct owners. */
export function checkKycDraft(form: KycForm): string[] {
  const part = partsOf(form.applicantType);
  if (!part) return ["applicantType"];
  const out = loose("", "fields", part.body, form.fields);
  if (form.owners.length > part.own.max || !named(form.owners)) return [...out, "owners"];
  return [
    ...out,
    ...form.owners.flatMap((o) =>
      loose(`owners.${o.ownerId}.`, `owners.${o.ownerId}`, part.own, o.fields),
    ),
  ];
}

/** The fields of a complete application that need a correction. Today is a UTC date. */
export function checkKyc(form: KycForm, today: string): string[] {
  const out = checkKycDraft(form);
  const part = partsOf(form.applicantType);
  if (!part) return out;
  const { body, own } = part;
  out.push(
    ...answers("", body, form.fields, today),
    ...papers("", body, form.fields, form.documents),
  );
  const stray = form.documents.some(
    ({ slot, ownerId }) =>
      !(ownerId ? own : body).attachments.some((a) => a.slot === slot) ||
      (ownerId && !form.owners.some((o) => o.ownerId === ownerId)),
  );
  if (stray) out.push("attachments");
  if (form.owners.length < own.min) out.push("owners");
  if (named(form.owners)) {
    for (const { ownerId, fields } of form.owners) {
      const prefix = `owners.${ownerId}.`;
      out.push(
        ...answers(prefix, own, fields, today),
        ...papers(prefix, own, fields, form.documents, ownerId),
      );
    }
    out.push(...together(own.rules, form));
  }
  return [...new Set(out)];
}
