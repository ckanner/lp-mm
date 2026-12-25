import { isBlank, type KycQuestion, kycKind } from "@lpmm/contracts/kyc";
import { type ApplicantType, isMessage, kycFields } from "@lpmm/contracts/wallet";
import { memo, useCallback, useId } from "react";
import type { Application } from "./application";
import { countriesOf, fieldKey, hintOf, textAt } from "./labels";
import { useText } from "./text";

type Control = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
type Props = Readonly<{
  application: Application;
  type: ApplicantType;
  /** Empty for a question about the applicant itself. */
  ownerId: string;
  question: KycQuestion;
  /** Nothing was answered, or not in the right way. */
  flaw: "missing" | "wrong" | undefined;
  epoch: number;
  /** The last day that a date may have. */
  today: string;
}>;

export const questionName = (ownerId: string, id: string) =>
  ownerId ? `owners.${ownerId}.${id}` : id;

export const flawAt = (application: Application, name: string) => {
  if (!application.read().flaws.includes(name)) return undefined;
  return isBlank(application.value(name)) ? "missing" : "wrong";
};

/** The control of a form that a name of the preview belongs to. */
export function controlAt(form: HTMLFormElement, name: string) {
  const all = [...form.elements] as Control[];
  return all.find((control) => control.name === name);
}

/** What a list offers, or undefined for free text. */
function useChoices(type: string): readonly (readonly [string, string])[] | undefined {
  const { locale, t } = useText();
  const { algorithm, values } = kycKind(type);
  if (algorithm === "iso3166-1-alpha2") return countriesOf(locale);
  if (algorithm === "usStates") return kycFields.usStates.map((code) => [code, code]);
  return values?.map((value) => [value, textAt(t, `kyc.option.${type}.${value}`)]);
}

/** One question of the shared matrix. Neither its answer nor its rule lives here. */
function QuestionField(props: Props) {
  const { application, type, ownerId, question, flaw, epoch, today } = props;
  const wrong = flaw !== undefined;
  const { t } = useText();
  const { id, type: kind, must } = question;
  const key = useId();
  const choices = useChoices(kind);
  const name = questionName(ownerId, id);
  // A value prop would copy the answer into the document. Other answers may
  // replace those on the page, and then every control takes its own again.
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new epoch has other answers.
  const fill = useCallback(
    (control: Control | null) => {
      if (!control) return;
      const value = application.value(name);
      if (control instanceof HTMLInputElement && ["radio", "checkbox"].includes(control.type))
        control.checked = control.value === value;
      else control.value = value;
      // Not one of the choices: it has to be chosen again.
      if (control instanceof HTMLSelectElement && control.selectedIndex < 0) control.value = "";
    },
    [application, name, epoch],
  );
  const label = fieldKey(type, ownerId !== "", id);
  const about = hintOf(t, label, must);
  let reason = "";
  if (kind === "accepted") reason = t("kyc.wrong.accepted");
  else if (flaw === "missing") reason = t(choices ? "kyc.choose" : "form.required");
  else if (wrong) {
    const keys = [`kyc.rule.${id}`, `kyc.wrong.${kind}`];
    const other = choices ? "kyc.choose" : "kyc.wrong.text";
    reason = t(keys.find(isMessage) ?? other, { max: `${kycKind(kind).max}` });
  }
  const shared = {
    name,
    ref: fill,
    "aria-describedby":
      [about && `${key}-hint`, wrong && `${key}-wrong`].filter(Boolean).join(" ") || undefined,
  };
  const single = {
    ...shared,
    id: key,
    autoComplete: "off",
    "aria-required": must,
    "aria-invalid": wrong,
    onChange: (event: { currentTarget: Control }) =>
      application.write(name, event.currentTarget.value),
  };
  const notes = (
    <>
      {about && <small id={`${key}-hint`}>{about}</small>}
      {wrong && (
        <small id={`${key}-wrong`} className="wallet-wrong">
          {reason}
        </small>
      )}
    </>
  );
  if (kind === "accepted")
    return (
      <div className="wallet-field kyc-wide">
        <label className="kyc-choice">
          <input
            {...shared}
            type="checkbox"
            value="true"
            aria-required={must}
            aria-invalid={wrong}
            onChange={(event) => application.write(name, event.currentTarget.checked ? "true" : "")}
          />
          <span>{textAt(t, label)}</span>
        </label>
        {notes}
      </div>
    );
  if (kind === "boolean" && choices)
    return (
      <div
        className="wallet-field kyc-wide"
        role="radiogroup"
        aria-labelledby={key}
        aria-describedby={shared["aria-describedby"]}
        aria-required={must}
        aria-invalid={wrong}
      >
        <span id={key} className="kyc-label">
          {textAt(t, label)}
        </span>
        <div className="kyc-choices">
          {choices.map(([value, text]) => (
            <label key={value} className="kyc-choice">
              <input
                type="radio"
                name={name}
                ref={fill}
                value={value}
                onChange={() => application.write(name, value)}
              />
              <span>{text}</span>
            </label>
          ))}
        </div>
        {notes}
      </div>
    );
  return (
    <div className={kind === "longText" ? "wallet-field kyc-wide" : "wallet-field"}>
      <label htmlFor={key}>{textAt(t, label)}</label>
      {choices ? (
        <select {...single}>
          <option value="">{t("kyc.choose")}</option>
          {choices.map(([value, text]) => (
            <option key={value} value={value}>
              {text}
            </option>
          ))}
        </select>
      ) : kind === "longText" ? (
        <textarea {...single} rows={4} />
      ) : (
        <input
          {...single}
          type={inputs[kind] ?? "text"}
          inputMode={kind === "percent" ? "decimal" : undefined}
          max={kind === "date" ? today : undefined}
          spellCheck={false}
        />
      )}
      {notes}
    </div>
  );
}
const inputs: Readonly<Record<string, string>> = { date: "date", email: "email", phone: "tel" };

export const Question = memo(
  QuestionField,
  (a, b) =>
    a.question.id === b.question.id &&
    a.question.type === b.question.type &&
    a.question.must === b.question.must &&
    a.type === b.type &&
    a.ownerId === b.ownerId &&
    a.flaw === b.flaw &&
    a.epoch === b.epoch &&
    a.today === b.today,
);
