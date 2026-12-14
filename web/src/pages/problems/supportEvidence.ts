import { msg, t } from "../../i18n";

const PLAYLIST_WITHOUT_DELIVERY = msg(
  "Ether saw a playlist request but could not match it to any video or audio sent.",
);
const LIMITED_PLAYBACK_DETAIL = msg(
  "Playback details may be limited when Ether cannot identify the device.",
);
const REQUEST_RECEIVED = msg("Ether received a playback request");
const DATABASE_SLOW = msg("The database was slow to respond");
const DATABASE_WAIT = msg("Ether waited to write to the database");
const COPY_CHECKED = msg("Ether checked a copy for playback");
const APP_REQUEST = msg("The app made a request");

// Captures and saved problems carry English text for readers outside the console.
export function supportEvidenceText(text: string): string {
  switch (text) {
    case PLAYLIST_WITHOUT_DELIVERY:
      return t(PLAYLIST_WITHOUT_DELIVERY);
    case LIMITED_PLAYBACK_DETAIL:
      return t(LIMITED_PLAYBACK_DETAIL);
    case REQUEST_RECEIVED:
      return t(REQUEST_RECEIVED);
    case DATABASE_SLOW:
      return t(DATABASE_SLOW);
    case DATABASE_WAIT:
      return t(DATABASE_WAIT);
    case COPY_CHECKED:
      return t(COPY_CHECKED);
    case APP_REQUEST:
      return t(APP_REQUEST);
    default:
      return text;
  }
}

export function supportObservationText(kind: string, code?: string): string {
  if (kind === "request.started") return t(REQUEST_RECEIVED);
  if (kind === "request") return t(APP_REQUEST);
  switch (code) {
    case "sqlite writer waited":
      return t(DATABASE_WAIT);
    case "store: slow query":
    case "store: slow tx begin":
      return t(DATABASE_SLOW);
    case "stream release validation":
      return t(COPY_CHECKED);
    default:
      return kind;
  }
}

export function supportOutcomeText(outcome: string): string {
  switch (outcome) {
    case "ok":
      return t("Passed");
    case "canceled":
      return t("Cancelled");
    case "timeout":
      return t("Timed out");
    case "failed":
      return t("Failed");
    default:
      return "";
  }
}
