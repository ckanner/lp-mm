import {
  type Currency,
  type MessageKey,
  type Network,
  type Rail,
  walletValues,
} from "@lpmm/contracts/wallet";
import { Qr } from "@lpmm/ui/Qr";
import { type ReactNode, useId, useState } from "react";
import type { Output } from "./api";
import { formatMoney, formatTime } from "./format";
import { Load } from "./Load";
import type { Own } from "./Settings";
import { useText } from "./text";

const currencies = Object.keys(walletValues.currencies) as Currency[];
const parts = [
  ["assets.available", "available"],
  ["assets.frozen", "frozen"],
  ["assets.held", "held"],
] as const;
/** The only one of its kind. Two of them contradict each other. */
export function only<T>(rows: readonly T[]): T | undefined {
  return rows.length === 1 ? rows[0] : undefined;
}

export function Fact({ name, children }: { name: MessageKey; children: ReactNode }) {
  const { t } = useText();
  return (
    <div>
      <dt>{t(name)}</dt>
      <dd>{children}</dd>
    </div>
  );
}

/** Every number and its time come from the server. Nothing is added up here. */
function Overview({ overview }: { overview: Output<"readAssets"> }) {
  const { locale, t } = useText();
  const { estimatedUsd, asOf, items } = overview;
  const none = t("assets.none");
  const estimate = estimatedUsd === undefined ? none : formatMoney(estimatedUsd, "USD");
  return (
    <>
      <p className="wallet-total">
        <span>{t("assets.estimate")}</span>
        <strong>{estimate}</strong>
      </p>
      <p>{t("assets.estimateNote")}</p>
      <p>{t("assets.asOf", { time: formatTime(asOf, locale) })}</p>
      <div className="wallet-cards">
        {currencies.map((currency) => {
          const row = only(items.filter((item) => item.currency === currency));
          const money = (part: (typeof parts)[number][1]) =>
            row ? formatMoney(row[part], currency) : none;
          return (
            <section key={currency} aria-label={currency}>
              <h2>
                {t(`currency.${currency}`)} {currency}
              </h2>
              <dl className="facts">
                {parts.map(([name, part]) => (
                  <Fact key={part} name={name}>
                    {money(part)}
                  </Fact>
                ))}
              </dl>
            </section>
          );
        })}
      </div>
      <p>{t("assets.heldHint")}</p>
    </>
  );
}

export function Missing() {
  const { t } = useText();
  return <p className="notice">{t("problem.NOT_FOUND")}</p>;
}

export function Assets({ visit }: Own) {
  const { t } = useText();
  const [round, again] = useState(0);
  return (
    <>
      <Load key={round} visit={visit} name="readAssets">
        {(overview) => (overview ? <Overview overview={overview} /> : <Missing />)}
      </Load>
      <button type="button" className="wallet-plain" onClick={() => again(round + 1)}>
        {t("assets.refresh")}
      </button>
    </>
  );
}

/** Something to copy, and whether that worked. */
export function Copied({ name, value }: { name: MessageKey; value: string }) {
  const { t } = useText();
  const [said, say] = useState<MessageKey>();
  async function copy() {
    // The same words again would not be read out.
    say(undefined);
    try {
      await navigator.clipboard.writeText(value);
      say("copy.done");
    } catch {
      say("copy.failed");
    }
  }
  return (
    <div>
      <dt>{t(name)}</dt>
      <dd>
        <span className="wallet-value">{value}</span>
        <button
          type="button"
          className="wallet-plain"
          aria-label={`${t("action.copy")} ${t(name)}`}
          onClick={copy}
        >
          {t("action.copy")}
        </button>
        <small role="status">{said && t(said)}</small>
      </dd>
    </div>
  );
}

type Instructions = Output<"readDepositInstructions">;

function Wire({ wire }: { wire: NonNullable<Instructions["wire"]> }) {
  const { t } = useText();
  const closed = t("shell.notOpen");
  return (
    <>
      <p>{t("wire.warning")}</p>
      <dl className="facts">
        <Copied name="wire.holder" value={wire.holderName} />
        <Copied name="wire.bank" value={wire.bankName} />
        <Copied name="wire.bankAddress" value={wire.bankAddress} />
        <Copied name="wire.account" value={wire.accountNumber} />
        {wire.routingNumber ? (
          <Copied name="wire.routing" value={wire.routingNumber} />
        ) : (
          <Fact name="wire.routing">{closed}</Fact>
        )}
        {wire.swiftCode ? (
          <Copied name="wire.swift" value={wire.swiftCode} />
        ) : (
          <Fact name="wire.swift">{closed}</Fact>
        )}
        {wire.reference ? (
          <Copied name="wire.reference" value={wire.reference} />
        ) : (
          <Fact name="wire.reference">{t("wire.noReference")}</Fact>
        )}
      </dl>
      {wire.reference && <p className="wallet-wrong">{t("wire.referenceWarning")}</p>}
    </>
  );
}

function Chain({ chain }: { chain: Instructions["chains"][number] }) {
  const { t } = useText();
  const rail = chain.network as Rail;
  const network = t(`rail.${rail}`);
  return (
    <>
      <p className="wallet-wrong">{t("chain.warning", { network })}</p>
      <div className="wallet-qr">
        <Qr value={chain.address} title={t("chain.qr", { network })} />
      </div>
      <dl className="facts">
        <Copied name="chain.address" value={chain.address} />
        <Fact name="chain.minimum">{formatMoney(chain.minimum, walletValues.rails[rail])}</Fact>
        <Fact name="chain.confirmations">{chain.confirmations}</Fact>
      </dl>
    </>
  );
}

const network = "network";

/** One network at a time, and none until the customer has chosen it. */
function Chains({ visit, chains }: Pick<Own, "visit"> & { chains: Instructions["chains"] }) {
  const { t } = useText();
  const { desk, work } = visit;
  const id = useId();
  const [chosen, choose] = useState(() => desk.draft(work.view, network));
  const open = walletValues.networks.map(
    (name: Network) => [name, only(chains.filter((chain) => chain.network === name))] as const,
  );
  const chain = open.find(([name]) => name === chosen)?.[1];
  return (
    <>
      <div role="radiogroup" aria-labelledby={id} className="kyc-form">
        <span id={id} className="kyc-label">
          {t("chain.choose")}
        </span>
        <div className="kyc-choices">
          {open.map(([name, found]) => (
            <label key={name} className="kyc-choice">
              <input
                type="radio"
                name={network}
                value={name}
                checked={name === chosen}
                disabled={!found}
                onChange={() => {
                  desk.type(work.view, network, name);
                  choose(name);
                }}
              />
              <span>
                {t(`rail.${name}`)}
                {!found && ` · ${t("shell.notOpen")}`}
              </span>
            </label>
          ))}
        </div>
      </div>
      {chain && <Chain key={chain.network} chain={chain} />}
    </>
  );
}

export function Deposit({ visit }: Own) {
  const { t } = useText();
  const closed = <p className="notice">{t("shell.notOpen")}</p>;
  return (
    <>
      {visit.sandbox && <p className="notice kyc-sandbox">{t("deposit.sandbox")}</p>}
      <Load visit={visit} name="readDepositInstructions">
        {(found) =>
          found ? (
            <>
              <section aria-labelledby="deposit-wire">
                <h2 id="deposit-wire">{t("wire.title")}</h2>
                {found.wire ? <Wire wire={found.wire} /> : closed}
              </section>
              <section aria-labelledby="deposit-chain">
                <h2 id="deposit-chain">{t("chain.title")}</h2>
                {found.chains.length ? <Chains visit={visit} chains={found.chains} /> : closed}
              </section>
            </>
          ) : (
            <Missing />
          )
        }
      </Load>
    </>
  );
}
