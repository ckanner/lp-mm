import type { WalletOwner, WalletPaper } from "@lpmm/contracts/walletreview";
import type { Access } from "@lpmm/session/identity";
import { grouped } from "@lpmm/ui/Amount";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useId, useRef, useState } from "react";
import { mediaName, paperStates, slots } from "./walletLabels";
import { lookPaper, type PaperRequest, useLook } from "./walletLooks";

type Source = Pick<PaperRequest, "applicationId" | "version" | "recoveryId">;
type Shared = {
  access: Access;
  source: Source;
  /** The case that a look is recorded for. Empty while there is no valid one. */
  reference: string;
  ready: boolean;
  unseen: readonly string[];
  owners?: readonly WalletOwner[];
  /** Whether this person has to go through the documents before a decision. */
  required: boolean;
  /** Another page of something that is not complete yet has been looked at. */
  seen: () => void;
};

export function WalletPapers({
  papers,
  empty,
  ...shared
}: Shared & { papers: readonly WalletPaper[]; empty: string }) {
  if (!papers.length) return <p className="ops-muted">{empty}</p>;
  return (
    <ul className="wallet-papers">
      {papers.map((paper) => (
        <Paper key={paper.attachmentId} paper={paper} {...shared} />
      ))}
    </ul>
  );
}

function Paper({
  paper,
  access,
  source,
  reference,
  ready,
  unseen,
  owners = [],
  required,
  seen,
}: Shared & { paper: WalletPaper }) {
  const clock = useBusinessTime();
  const heading = useId();
  const title = useRef<HTMLHeadingElement>(null);
  const [large, enlarge] = useState(false);
  // The page that was asked for last. A failure or the end of the two minutes leads back to it.
  const [wanted, want] = useState(1);
  const [total, count] = useState(0);
  const missing = unseen.includes(paper.attachmentId);
  const { look, retry, close, value, busy, notice, open } = useLook(access, lookPaper, (image) => {
    count(image.pages);
    // Earlier looks count as well, and only the server knows them all.
    if (missing) seen();
  });
  const holder = owners.findIndex((owner) => owner.ownerId === paper.ownerId);
  const name = `${slots[paper.slot] ?? paper.slot}${holder < 0 ? "" : `（受益人 ${holder + 1}）`}`;
  const clean = paper.state === "CLEAN";
  function show(page: number) {
    if (busy) return;
    want(page);
    look({ ...source, attachmentId: paper.attachmentId, page: String(page), reference });
  }
  const allowed = clean && ready && !!reference;
  const label = value
    ? `隐藏第 ${value.page} 页`
    : open
      ? `用原编号重试第 ${wanted} 页`
      : `打开第 ${wanted} 页`;
  function hide() {
    close();
    // The button may go as well.
    title.current?.focus();
  }
  // The same words as on the button, and then which document it is.
  const named = (text: string) => `${text}，${name}`;
  return (
    <li>
      <section className="wallet-paper" aria-labelledby={heading}>
        <div className="ops-heading">
          <h4 id={heading} ref={title} tabIndex={-1}>
            {name}
          </h4>
          <span>
            {mediaName(paper.mediaType)} · {grouped(paper.sizeBytes)} 字节
          </span>
        </div>
        <p className="wallet-line">
          {paperStates[paper.state]}　上传于 {clock.at(paper.uploadedAt)}
        </p>
        {required && clean && (
          <p className="wallet-line" data-warn={missing}>
            {missing ? "您还没有看完每一页" : "您已看完每一页"}
          </p>
        )}
        {value && (
          <figure className="wallet-page" data-large={large}>
            {/* It scrolls, enlarged or not, so the keyboard has to reach it. */}
            <section
              className="wallet-sheet"
              // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrolling region
              tabIndex={0}
              aria-label={`${name}第 ${value.page} 页图像`}
            >
              <img
                src={value.address}
                alt={`${name}，第 ${value.page} 页，共 ${value.pages} 页`}
                draggable={false}
              />
            </section>
          </figure>
        )}
        {value?.plain && (
          <p className="ops-notice" data-warn="true" role="alert">
            这一页几乎只有一种颜色，可能是空白页。请放大核对。有空白页就要求客户重新提交。
          </p>
        )}
        <p role="status" className="wallet-line">
          {busy
            ? `正在打开第 ${wanted} 页…`
            : value
              ? `正在显示第 ${value.page} 页，共 ${value.pages} 页。两分钟后自动清除。`
              : notice}
        </p>
        {(value || allowed) && (
          <div className="ops-actions">
            {/* What is open can always be hidden, whatever has become of the reference. */}
            <button
              type="button"
              className="ops-secondary"
              aria-label={named(label)}
              aria-disabled={!!busy}
              onClick={() => (value ? hide() : open ? retry(open) : show(wanted))}
            >
              {label}
            </button>
            {allowed && total > 0 && (
              <>
                <button
                  type="button"
                  className="ops-secondary"
                  aria-label={named("上一页")}
                  aria-disabled={!!busy || wanted === 1}
                  onClick={() => wanted > 1 && show(wanted - 1)}
                >
                  上一页
                </button>
                <button
                  type="button"
                  className="ops-secondary"
                  aria-label={named("下一页")}
                  aria-disabled={!!busy || wanted === total}
                  onClick={() => wanted < total && show(wanted + 1)}
                >
                  下一页
                </button>
              </>
            )}
            {value && (
              <button
                type="button"
                className="ops-secondary"
                aria-label={named(large ? "缩小" : "放大")}
                onClick={() => enlarge(!large)}
              >
                {large ? "缩小" : "放大"}
              </button>
            )}
          </div>
        )}
      </section>
    </li>
  );
}
