import { t } from "../../i18n";

export function ArrReleasePolicy({ kind }: { kind: "radarr" | "sonarr" }) {
  return (
    <p className="text-sm text-fg-muted">
      {kind === "radarr"
        ? t(
            "Follows Radarr: shows what Radarr has downloaded. Radarr's Minimum Availability decides when new movies arrive.",
          )
        : t(
            "Follows Sonarr: shows what Sonarr has downloaded. Sonarr decides when new episodes arrive.",
          )}
    </p>
  );
}
