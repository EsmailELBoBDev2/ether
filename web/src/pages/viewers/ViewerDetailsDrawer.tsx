import { Button, Spinner, toast } from "@braedonsaunders/appkit-ui";
import { useId, useState } from "react";
import { Link } from "react-router-dom";
import { ActionMenu } from "../../components/ActionMenu";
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
  const isKid = kid.data?.kids.state === "kids";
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
          <div className="flex w-full items-center justify-between gap-2">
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
      headerActions={
        <ActionMenu
          items={[
            { key: "edit", label: t("Edit profile"), onSelect: () => setAction("edit") },
            ...(!isOwner && kid.data
              ? [
                  {
                    key: "kid",
                    label: isKid ? t("Kid profile settings") : t("Mark as kid profile"),
                    onSelect: () => setAction("kid"),
                  },
                ]
              : []),
            {
              key: "history",
              label: t("Clear watch history"),
              danger: true,
              onSelect: () => setAction("history"),
            },
          ]}
        />
      }
      footer={
        <div className="flex w-full items-center justify-between gap-2">
          <Button type="button" variant="outline" disabled={savingLimits} onClick={onClose}>
            {t("Close")}
          </Button>
          {isKid && (
            <Button form={limitsForm} type="submit" disabled={savingLimits}>
              {t("Save")}
            </Button>
          )}
        </div>
      }
    >
      <div className="space-y-5 divide-y divide-border">
        {kid.data?.kids.state === "kids" && (
          <ViewerKidControls
            id={id}
            rating={rating}
            formId={limitsForm}
            onBusy={setSavingLimits}
            details={kid.data}
            groups={groups.data ?? []}
            onChanged={kid.setData}
            onSaved={() => {
              onChanged();
              void kid.reload();
            }}
          />
        )}
        <ViewerProfilePIN id={id} pinRequired={pinRequired} onChange={onPINChange} />
        <section className="space-y-3 pt-4">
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
