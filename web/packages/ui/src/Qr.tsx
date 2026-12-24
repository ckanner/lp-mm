import { QRCodeSVG } from "@rc-component/qrcode";

/** Drawn in this page. What it encodes is never sent anywhere. */
export function Qr({ value, title }: { value: string; title: string }) {
  return <QRCodeSVG value={value} size={200} level="M" marginSize={4} title={title} />;
}
