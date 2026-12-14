import { msg, t } from "../../i18n";

const PLAYLIST_WITHOUT_DELIVERY = msg(
  "Ether saw a playlist request but could not match it to any video or audio sent.",
);

// Captures and saved problems carry English text for readers outside the console.
export function supportEvidenceText(text: string): string {
  return text === PLAYLIST_WITHOUT_DELIVERY ? t(PLAYLIST_WITHOUT_DELIVERY) : text;
}
