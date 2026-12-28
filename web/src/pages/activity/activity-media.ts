import { t, tc } from "../../i18n";

type Medium = "video" | "audio" | "book" | "photo" | "unknown";

export function activityMedium(
  item: { mediaClass?: string; pluginItem?: boolean },
  liveTV = false,
): Medium {
  if (liveTV) return "video";
  switch (item.mediaClass) {
    case "music":
    case "audiobook":
    case "podcast":
      return "audio";
    case "book":
      return "book";
    case "photo":
      return "photo";
    case "video":
      return "video";
    default:
      return item.pluginItem ? "unknown" : "video";
  }
}

export function hasPlaybackFigures(medium: Medium) {
  return medium !== "book" && medium !== "photo";
}

export function activityNow(medium: Medium) {
  switch (medium) {
    case "audio":
      return t("Listening now");
    case "book":
      return t("Reading now");
    case "photo":
      return t("Viewing now");
    case "unknown":
      return t("In use");
    default:
      return t("Streaming now");
  }
}

export function activityPast(medium: Medium) {
  switch (medium) {
    case "audio":
      return t("Listened");
    case "book":
      return tc("activity history status", "Read");
    case "photo":
      return t("Viewed");
    case "unknown":
      return t("In use");
    default:
      return t("Watched");
  }
}

export function historyDevice(play: {
  device: string;
  platform: string;
  pluginName?: string;
  clientProtocol?: string;
}) {
  const label = play.device || play.platform;
  if (
    play.pluginName &&
    (!label || `plugin:${label}` === play.clientProtocol || label === play.clientProtocol)
  ) {
    return play.pluginName;
  }
  return label;
}
