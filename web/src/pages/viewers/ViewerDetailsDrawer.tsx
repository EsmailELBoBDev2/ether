import { Spinner } from "@braedonsaunders/appkit-ui";
import { Link } from "react-router-dom";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { t } from "../../i18n";
import { useAsync } from "../../lib/hooks";
import { loadViewerGroups } from "./ViewerGroups";
import { ViewerProfilePIN } from "./ViewerProfilePIN";

export function ViewerDetailsDrawer({
  id,
  name,
  pinRequired,
  onPINChange,
  onClose,
}: {
  id: number;
  name: string;
  pinRequired: boolean;
  onPINChange: (required: boolean) => void;
  onClose: () => void;
}) {
  const groups = useAsync(loadViewerGroups, []);
  const memberships = groups.data?.filter((group) => group.viewerIds.includes(id));

  return (
    <Drawer open onClose={onClose} title={name} documentTitle={t("Details")}>
      <div className="space-y-4">
        <ViewerProfilePIN id={id} pinRequired={pinRequired} onChange={onPINChange} />
        <section className="space-y-3 rounded-xl border border-border bg-surface p-5">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <h2 className="font-semibold">{t("Groups")}</h2>
            <Link to="/viewers/groups" className="text-sm text-primary hover:underline">
              {t("Manage groups")}
            </Link>
          </div>
          {groups.error ? (
            <ErrorPanel error={groups.error} onRetry={() => void groups.reload()} />
          ) : !memberships ? (
            <Spinner label={t("Loading")} />
          ) : memberships.length ? (
            <ul className="space-y-1 text-sm">
              {memberships.map((group) => (
                <li key={group.id}>{group.name}</li>
              ))}
            </ul>
          ) : (
            <p className="text-sm text-fg-muted">{t("None")}</p>
          )}
        </section>
      </div>
    </Drawer>
  );
}
