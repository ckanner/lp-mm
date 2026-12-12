import { useEffect, useState } from "react";

export function clockStart() {
  return { tick: performance.now(), wall: Date.now() };
}

export function calibrate(
  started: ReturnType<typeof clockStart>,
  source: { serverTime: string; expiresAt: string },
) {
  return {
    ...started,
    lifetime: Date.parse(source.expiresAt) - Date.parse(source.serverTime),
  };
}

export type Clock = ReturnType<typeof calibrate>;

// Subtract the entire round trip conservatively. Moving the workstation clock
// backwards cannot extend a quote. Sleep is covered even on paused tick clocks.
export function secondsLeft(clock: Clock) {
  const elapsed = Math.max(performance.now() - clock.tick, Date.now() - clock.wall, 0);
  return Math.max(0, Math.ceil((clock.lifetime - elapsed) / 1000));
}

export function isLive(seconds: number | undefined) {
  return seconds !== undefined && Number.isFinite(seconds) && seconds > 0;
}
export function useCountdown(clock: Clock | undefined) {
  const [, refresh] = useState(0);
  useEffect(() => {
    if (!clock) return;
    const sync = () => refresh((revision) => revision + 1);
    const interval = window.setInterval(sync, 250);
    document.addEventListener("visibilitychange", sync);
    return () => {
      window.clearInterval(interval);
      document.removeEventListener("visibilitychange", sync);
    };
  }, [clock]);
  return clock && secondsLeft(clock);
}

export function QuoteClock({ seconds }: { seconds: number | undefined }) {
  if (seconds === undefined || !Number.isFinite(seconds))
    return <span role="status">时间未同步</span>;
  if (seconds <= 0)
    return (
      <span role="status" className="expired">
        报价已过期
      </span>
    );
  return (
    <span className="quote-clock" data-soon={seconds <= 5}>
      <span role="timer">
        剩余 <b>{seconds}</b> 秒
      </span>
      <span className="visually-hidden" role="status">
        {seconds <= 5 && "报价即将过期"}
      </span>
    </span>
  );
}
