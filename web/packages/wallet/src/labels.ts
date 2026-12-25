import { kycKind, kycTypeOf } from "@lpmm/contracts/kyc";
import {
  type ApplicantType,
  countryCodes,
  countryNames,
  isMessage,
  type Locale,
  type MessageKey,
} from "@lpmm/contracts/wallet";
import type { ApplicationState, Content } from "./application";

type Translate = (key: MessageKey, params?: Readonly<Record<string, string>>) => string;
const owned = /^owners\.([^.]+)\.(.+)$/;
const general: Readonly<Record<string, MessageKey>> = {
  owners: "kyc.owners",
  attachments: "kyc.papers.extra",
};

export function fieldKey(type: ApplicantType, owner: boolean, id: string) {
  const section = owner ? "owner" : type === "BUSINESS" ? "business" : "individual";
  return `kyc.field.${section}.${id}`;
}
/** The label of a key made from the matrix. */
export const textAt = (t: Translate, key: string): string =>
  isMessage(key) ? t(key) : t("kyc.details");

/** The hint of a question or a document. Without one it says what may be left out. */
export function hintOf(t: Translate, key: string, must: boolean): string {
  const hint = `${key}.hint`;
  if (isMessage(hint)) return t(hint);
  return must ? "" : t("kyc.optional");
}

/** What a name of the preview, or of the server, is called on this page. */
export function labelOf(
  t: Translate,
  { type = "INDIVIDUAL", forms }: ApplicationState,
  name: string,
) {
  const [, ownerId, inner] = owned.exec(name) ?? [];
  const id = inner ?? name;
  const slot = id.startsWith("attachments.") && id.slice("attachments.".length);
  const key = slot ? `kyc.slot.${slot}` : fieldKey(type, ownerId !== undefined, id);
  const label = general[id] ? t(general[id]) : textAt(t, key);
  if (!ownerId) return label;
  const n = forms[type].owners.findIndex((owner) => owner.ownerId === ownerId) + 1;
  // A document may outlast its owner, whom this page does not list any more.
  return `${n ? t("kyc.owner", { n: String(n) }) : t("kyc.owner.gone")} · ${label}`;
}

const sortedCountries = new Map<Locale, readonly (readonly [string, string])[]>();
/** Every country with its name, in the order of the reader's language. */
export function countriesOf(locale: Locale) {
  const known = sortedCountries.get(locale);
  if (known) return known;
  const name = countryNames(locale);
  const { compare } = new Intl.Collator(locale);
  const all = countryCodes
    .map((code) => [code, name(code)] as const)
    .sort(([, a], [, b]) => compare(a, b));
  sortedCountries.set(locale, all);
  return all;
}

function shown(t: Translate, locale: Locale, type: string, value: string) {
  if (!value) return t("kyc.conflict.empty");
  if (kycKind(type).algorithm === "iso3166-1-alpha2")
    return countriesOf(locale).find(([code]) => code === value)?.[1] ?? value;
  const key = `kyc.option.${type}.${value}`;
  return isMessage(key) ? t(key) : value;
}

type Difference = Readonly<{ name: string; label: string; mine: string; theirs: string }>;
/** Where two versions of an application differ. Declarations belong to neither. */
export function differences(
  t: Translate,
  locale: Locale,
  mine: Content,
  theirs: Content,
): readonly Difference[] {
  const type = mine.applicantType as ApplicantType;
  if (type !== theirs.applicantType)
    return [
      {
        name: "applicantType",
        label: t("kyc.type"),
        mine: t(`applicantType.${type}`),
        theirs: t(`applicantType.${theirs.applicantType as ApplicantType}`),
      },
    ];
  type Values = Content["fields"];
  function compare(prefix: string, before: string, a: Values, b: Values): Difference[] {
    const owner = prefix !== "";
    return [...new Set([...Object.keys(a), ...Object.keys(b)])]
      .filter((id) => a[id] !== b[id] && kycTypeOf(type, id, owner) !== "accepted")
      .map((id) => {
        const kind = kycTypeOf(type, id, owner);
        return {
          name: prefix + id,
          label: before + textAt(t, fieldKey(type, owner, id)),
          mine: shown(t, locale, kind, a[id] ?? ""),
          theirs: shown(t, locale, kind, b[id] ?? ""),
        };
      });
  }
  const both = new Set([...mine.owners, ...theirs.owners].map((owner) => owner.ownerId));
  const people = [...both].flatMap((ownerId) => {
    const at = ({ owners }: Content) => owners.findIndex((owner) => owner.ownerId === ownerId);
    const [here, there] = [at(mine), at(theirs)];
    // The two lists count differently. A number alone would name somebody else.
    const label =
      here < 0
        ? t("kyc.owner.saved", { n: String(there + 1) })
        : t("kyc.owner", { n: String(here + 1) });
    const [a, b] = [mine.owners[here], theirs.owners[there]];
    if (a && b) return compare(`owners.${ownerId}.`, `${label} · `, a.fields, b.fields);
    const known = (row: typeof a) => t(row ? "kyc.conflict.present" : "kyc.conflict.absent");
    return [{ name: ownerId, label, mine: known(a), theirs: known(b) }];
  });
  return [...compare("", "", mine.fields, theirs.fields), ...people];
}
