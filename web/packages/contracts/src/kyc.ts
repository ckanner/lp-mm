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
/** Asks about a field of the same section. */
type Condition<Id extends string = string> =
  | (Asks<Id> & { readonly in: readonly string[]; readonly atLeast?: never })
  | (Asks<Id> & { readonly in?: never; readonly atLeast: "ownershipThreshold" })
  | {
      readonly any: readonly Condition<Id>[];
      readonly field?: never;
      readonly in?: never;
      readonly atLeast?: never;
    };
interface Asks<Id extends string> {
  readonly field: Id;
  readonly any?: never;
}
type Need<Id extends string> = boolean | Condition<Id>;
interface Section<Id extends string = string> {
  readonly fields: readonly {
    readonly id: Id;
    readonly type: keyof typeof kycFields.types;
    readonly tier: string;
    readonly required: Need<Id>;
    readonly otherwise?: "optional";
    readonly typeWhen?: readonly {
      readonly when: Condition<Id>;
      readonly type: keyof typeof kycFields.types;
    }[];
  }[];
  readonly attachments: readonly { readonly slot: string; readonly required: Need<Id> }[];
}
type Rule<Id extends string = string, Applicant extends string = string> = {
  readonly id: string;
  readonly when?: Condition<Applicant>;
} & (
  | (Part<Id> & { readonly each: Condition<Id>; readonly atLeastOne?: never })
  | (Part<Applicant | "owners"> & { readonly each?: never; readonly atLeastOne: Condition<Id> })
  | {
      readonly reports: Applicant | "owners";
      readonly each?: never;
      readonly atLeastOne?: never;
      readonly none: Condition<Id>;
    }
);
interface Part<Id extends string> {
  readonly reports: Id;
  readonly none?: never;
}
interface Owners<Id extends string = string, Applicant extends string = string>
  extends Section<Id> {
  readonly min: number;
  readonly max: number;
  readonly idPattern: string;
  readonly rules: readonly Rule<Id, Applicant>[];
}
export interface Kind {
  readonly max?: number;
  readonly scale?: 2;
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

type IdOf<S extends { readonly fields: readonly { readonly id: string }[] }> =
  S["fields"][number]["id"];
interface Business<Id extends string, Owner extends string> extends Section<Id> {
  readonly owners: Owners<Owner, Id>;
}
interface Matrix {
  readonly version: number;
  readonly notes: Values;
  readonly ownershipThreshold: string;
  readonly restrictedCountries: readonly string[];
  readonly usStates: readonly string[];
  readonly upload: { readonly maxBytes: number; readonly mediaTypes: readonly string[] };
  readonly blank: string;
  readonly types: Readonly<Record<string, Kind>>;
  readonly individual: Section<IdOf<typeof kycFields.individual>>;
  readonly business: Business<
    IdOf<typeof kycFields.business>,
    IdOf<typeof kycFields.business.owners>
  >;
  readonly recovery: Pick<Section, "attachments">;
}
type KeyOf<T> = T extends unknown ? keyof T : never;
type At<T, K> = T extends unknown ? (K extends keyof T ? T[K] : never) : never;
/** The member names, at any depth, that a value has and its shape does not. */
type Unknown<T, Shape> = T extends readonly (infer E)[]
  ? Unknown<E, At<Shape, number>>
  : T extends object
    ? { [K in keyof T]: K extends KeyOf<Shape> ? Unknown<T[K], At<Shape, K>> : K }[keyof T]
    : never;

// Fails to compile when the matrix has a rule that is not known here: a member that nobody
// reads, or a condition about a field that does not exist.
const matrix: Unknown<typeof kycFields, Matrix> extends never ? Matrix : never = kycFields;
const kinds = matrix.types;
const nobody: Owners = {
  fields: [],
  attachments: [],
  min: 0,
  max: 0,
  idPattern: "",
  rules: [],
};
const parts: Readonly<Record<ApplicantType, { body: Section; own: Owners }>> = {
  INDIVIDUAL: { body: matrix.individual, own: nobody },
  BUSINESS: { body: matrix.business, own: matrix.business.owners },
};
const blank = new RegExp(kycFields.blank, "u");
const ownerIds = new RegExp(kycFields.business.owners.idPattern, "u");
const share = new RegExp(kycFields.types.percent.pattern, "u");

const kindOf = (name: string) => kinds[name] as Kind;
const partsOf = (type: string) =>
  Object.hasOwn(parts, type) ? parts[type as ApplicantType] : undefined;
const answer = (values: Values, name: string) =>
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
  return c.in.includes(value);
}

/** Whether something must be there, and whether it must not. */
function needs(need: Need<string>, values: Values) {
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

/** The type of an answer, which another answer may narrow. */
const typeOf = (field: Section["fields"][number], values: Values): string =>
  field.typeWhen?.find((row) => holds(row.when, values))?.type ?? field.type;

function answers(prefix: string, section: Section, values: Values, today: string): string[] {
  return section.fields
    .filter((field) => {
      const value = answer(values, field.id);
      const { must, never } = needs(field.required, values);
      if (blank.test(value)) return must;
      return (
        (never && field.otherwise === undefined) ||
        !valid(kindOf(typeOf(field, values)), value, today)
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
    const { each } = rule;
    if (each)
      return form.owners
        .filter((o) => !holds(each, o.fields))
        .map((o) => `owners.${o.ownerId}.${rule.reports}`);
    const met = (c: Condition) => form.owners.some((o) => holds(c, o.fields));
    const wrong = rule.none ? met(rule.none) : !met(rule.atLeastOne);
    return wrong ? [rule.reports] : [];
  });
}

/** One question or document that a form asks for. It is optional unless it is a must. */
export interface KycQuestion {
  readonly id: string;
  readonly type: string;
  readonly must: boolean;
}
export interface KycPaper {
  readonly slot: string;
  readonly must: boolean;
}
export interface KycPlan {
  readonly questions: readonly KycQuestion[];
  readonly papers: readonly KycPaper[];
}
function plan(section: Section, values: Values): KycPlan {
  return {
    questions: section.fields.flatMap((field) => {
      const { must, never } = needs(field.required, values);
      if (never && field.otherwise === undefined) return [];
      return [{ id: field.id, type: typeOf(field, values), must }];
    }),
    papers: section.attachments.flatMap(({ slot, required }) => {
      const { must, never } = needs(required, values);
      return never ? [] : [{ slot, must }];
    }),
  };
}
/** What to ask, in the order of the matrix. What must be absent is left out. */
export const planKyc = (type: ApplicantType, values: Values) => plan(parts[type].body, values);
export const planKycOwner = (values: Values) => plan(matrix.business.owners, values);
/** How many owners a kind of applicant lists. */
export const kycOwners = (type: ApplicantType) => ({
  min: parts[type].own.min,
  max: parts[type].own.max,
});
/** What a page needs in order to ask: the choices, the length, the last day. */
export const kycKind = (type: string): Kind => kindOf(type);
export const isBlank = (value: string) => blank.test(value);
/** The type of a field whatever the other answers are, to show its value. */
export const kycTypeOf = (type: ApplicantType, id: string, owner: boolean): string =>
  parts[type][owner ? "own" : "body"].fields.find((field) => field.id === id)?.type ?? "text";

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
