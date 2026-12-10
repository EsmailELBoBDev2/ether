import { EmptyState } from "@braedonsaunders/appkit-ui";
import { ErrorPanel, LoadingRows } from "../../components/feedback";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { useAsync } from "../../lib/hooks";
import type { HubFrontendInfo } from "../apps/ConnectionHub";
import { XtreamLogins } from "../apps/XtreamLogins";

export function ViewerAppLogins({ viewer }: { viewer: number }) {
  const apps = useAsync((signal) => apiFetch<HubFrontendInfo[]>("/frontends", { signal }), []);
  if (apps.error) return <ErrorPanel error={apps.error} onRetry={() => void apps.reload()} />;
  if (!apps.data) return <LoadingRows rows={2} />;

  const loginApps = apps.data
    .filter(
      ({ descriptor, enabled }) =>
        enabled &&
        (descriptor.id === "xtream" ||
          (descriptor.id.startsWith("plugin:") && descriptor.auth === "query_credentials")),
    )
    .map(({ descriptor }) => ({
      key: descriptor.id,
      label:
        descriptor.id === "xtream" ? t("IPTV apps (Xtream)") : descriptor.name || descriptor.id,
    }));
  if (!loginApps.length) return <EmptyState title={t("No apps")} />;

  return (
    <div className="space-y-4">
      {loginApps.map(({ key, label }) => (
        <XtreamLogins key={key} viewer={viewer} surface={key} title={label} />
      ))}
    </div>
  );
}
