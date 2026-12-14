import { Button, Spinner, toast } from "@braedonsaunders/appkit-ui";
import { useId, useState } from "react";
import { Link } from "react-router-dom";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { ProfileEditor } from "./ProfileEditor";
import { KidProfileSwitch, useViewerKid, ViewerKidControls } from "./ViewerKidControls";
import { useAsync } from "../../lib/hooks";
import { loadViewerGroups } from "./ViewerGroups";
import { ViewerProfilePIN } from "./ViewerProfilePIN";

export function ViewerDetailsDrawer({
  id,
  name,
  pinRequired,
  isOwner,
  photo,
  rating,
  onChanged,
  onPINChange,
  onClose,
}: {
  id: number;
  name: string;
  pinRequired: boolean;
  isOwner: boolean;
  photo?: string;
  rating: string;
  onChanged: () => void;
  onPINChange: (required: boolean) => void;
  onClose: () => void;
}) {
  const groups = useAsync(loadViewerGroups, []);
  const memberships = groups.data?.filter((group) => group.viewerIds.includes(id));

  const kid = useViewerKid(id, !isOwner);
  const [action, setAction] = useState<"edit" | "history" | "kid">();
  const [clearing, setClearing] = useState(false);
  const [savingLimits, setSavingLimits] = useState(false);
  const limitsForm = useId();
  if (action === "edit") {
    return (
      <ProfileEditor
        name={name}
        photo={photo}
        path={`/users/${id}/profile`}
        onClose={() => setAction(undefined)}
        onSaved={onChanged}
      />
    );
  }
  if (action === "history") {
    return (
      <Drawer
        open
        title={t("Clear watch history")}
        onClose={() => setAction(undefined)}
        footer={
          <div className="flex justify-end gap-2">
            <Button variant="outline" disabled={clearing} onClick={() => setAction(undefined)}>
              {t("Cancel")}
            </Button>
            <Button
              variant="destructive"
              disabled={clearing}
              onClick={async () => {
                setClearing(true);
                try {
                  await apiFetch(`/users/${id}/history`, { method: "DELETE" });
                  toast.success(t("Watch history cleared"));
                  onChanged();
                  setAction(undefined);
                } catch {
                  toast.error(t("Could not clear watch history."));
                } finally {
                  setClearing(false);
                }
              }}
            >
              {t("Clear watch history")}
            </Button>
          </div>
        }
      >
        <p>{t("Clear what {name} has watched and where they left off?", { name })}</p>
      </Drawer>
    );
  }
  if (action === "kid" && kid.data) {
    return (
      <KidProfileSwitch
        id={id}
        details={kid.data}
        onClose={() => setAction(undefined)}
        onChanged={(next) => {
          kid.setData(next);
          onChanged();
          setAction(undefined);
        }}
      />
    );
  }

  return (
    <Drawer
      open
      onClose={onClose}
      title={name}
      documentTitle={t("Details")}
      footer={
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" onClick={() => setAction("edit")}>
            {t("Edit profile")}
          </Button>
          <Button variant="outline" onClick={() => setAction("history")}>
            {t("Clear watch history")}
          </Button>
          {!isOwner && kid.data && (
            <Button variant="outline" onClick={() => setAction("kid")}>
              {kid.data.kids.state === "kids"
                ? t("Kid profile settings")
                : t("Mark as kid profile")}
            </Button>
          )}
          {kid.data?.kids.state === "kids" && (
            <Button form={limitsForm} type="submit" disabled={savingLimits} className="ml-auto">
              {t("Save limits")}
            </Button>
          )}
        </div>
      }
    >
      <div className="space-y-4">
        {kid.data?.kids.state === "kids" && (
          <ViewerKidControls
            id={id}
            rating={rating}
            formId={limitsForm}
            onBusy={setSavingLimits}
            details={kid.data}
            onChanged={kid.setData}
            onSaved={() => {
              onChanged();
              void kid.reload();
            }}
          />
        )}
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
