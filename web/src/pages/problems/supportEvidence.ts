import { msg, t } from "../../i18n";

const PLAYLIST_WITHOUT_DELIVERY = msg(
  "Ether saw a playlist request but could not match it to any video or audio sent.",
);
const LIMITED_PLAYBACK_DETAIL = msg(
  "Playback details may be limited when Ether cannot identify the device.",
);

// Captures and saved problems carry English text for readers outside the console.
export function supportEvidenceText(text: string): string {
  switch (text) {
    case PLAYLIST_WITHOUT_DELIVERY:
      return t(PLAYLIST_WITHOUT_DELIVERY);
    case LIMITED_PLAYBACK_DETAIL:
      return t(LIMITED_PLAYBACK_DETAIL);
    default:
      return text;
  }
}
