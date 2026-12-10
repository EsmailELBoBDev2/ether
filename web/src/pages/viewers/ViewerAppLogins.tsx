import { EmptyState } from "@braedonsaunders/appkit-ui";
import { useSearchParams } from "react-router-dom";
import { ErrorPanel, LoadingRows } from "../../components/feedback";
import { PageSubtabs } from "../../components/layout";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { useAsync } from "../../lib/hooks";
import type { HubFrontendInfo } from "../apps/ConnectionHub";
import { XtreamLogins } from "../apps/XtreamLogins";

export function ViewerAppLogins({ viewer }: { viewer: number }) {
  const [search, setSearch] = useSearchParams();
  const apps = useAsync((signal) => apiFetch<HubFrontendInfo[]>("/frontends", { signal }), []);
  if (apps.error) return <ErrorPanel error={apps.error} onRetry={() => void apps.reload()} />;
  if (!apps.data) return <LoadingRows rows={2} />;

  const tabs = apps.data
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
  const active = tabs.find(({ key }) => key === search.get("app")) ?? tabs[0];
  if (!active) return <EmptyState title={t("No apps")} />;

  return (
    <div className="space-y-4">
      {tabs.length > 1 && (
        <PageSubtabs
          active={active.key}
          ariaLabel={t("App logins")}
          tabs={tabs}
          onSelect={(key) =>
            setSearch((previous) => {
              previous.set("app", key);
              return previous;
            })
          }
        />
      )}
      <XtreamLogins key={active.key} viewer={viewer} surface={active.key} title={active.label} />
    </div>
  );
}
