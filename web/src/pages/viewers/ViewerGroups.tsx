import {
  Button,
  Checkbox,
  Input,
  Label,
  Select,
  Spinner,
  confirmDialog,
} from "@braedonsaunders/appkit-ui";
import { useState, type FormEvent } from "react";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { loadViewers, viewerName } from "../../components/pickers";
import { t } from "../../i18n";
import { ApiError, apiFetch, errorMessage } from "../../lib/api";
import { useAsync } from "../../lib/hooks";

interface ViewerGroup {
  id: string;
  name: string;
  viewerIds: number[];
  revision: number;
}

const path = "/viewer-groups";
const emptyGroup = (): ViewerGroup => ({ id: "", name: "", viewerIds: [], revision: 0 });

export function ViewerGroups({ onClose }: { onClose: () => void }) {
  const state = useAsync(async (signal) => {
    const [{ groups }, viewers] = await Promise.all([
      apiFetch<{ groups: ViewerGroup[] }>(path, { signal }),
      loadViewers(true),
    ]);
    return { groups, viewers };
  }, []);
  const [groups, setGroups] = useState<ViewerGroup[]>();
  const [draft, setDraft] = useState<ViewerGroup>();
  const [query, setQuery] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const allGroups = groups ?? state.data?.groups ?? [];
  const group = draft ?? allGroups[0] ?? emptyGroup();
  const viewers = (state.data?.viewers ?? []).filter(
    (viewer) =>
      viewer.lifecycle?.source !== "dlnaGuest" &&
      viewerName(viewer).toLocaleLowerCase().includes(query.trim().toLocaleLowerCase()),
  );
  const select = (next: ViewerGroup) => {
    setDraft(next);
    setQuery("");
    setError("");
  };

  async function save(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const saved = await apiFetch<ViewerGroup>(group.id ? `${path}/${group.id}` : path, {
        method: group.id ? "PUT" : "POST",
        body: JSON.stringify({
          name: group.name,
          viewerIds: group.viewerIds,
          ...(group.id ? { revision: group.revision } : {}),
        }),
      });
      setGroups(
        [...allGroups.filter((existing) => existing.id !== saved.id), saved].sort((a, b) =>
          a.name.localeCompare(b.name),
        ),
      );
      setDraft(saved);
    } catch (err) {
      setError(profileError(err));
    } finally {
      setBusy(false);
    }
  }

  async function remove() {
    if (
      !(await confirmDialog({
        title: t("Delete group"),
        message: t("Delete {name}?", { name: group.name }),
        confirmLabel: t("Delete group"),
        tone: "danger",
      }))
    )
      return;
    setBusy(true);
    setError("");
    try {
      await apiFetch(`${path}/${group.id}`, {
        method: "DELETE",
        headers: { "If-Match": `"${group.revision}"` },
      });
      const remaining = allGroups.filter((existing) => existing.id !== group.id);
      setGroups(remaining);
      select(remaining[0] ?? emptyGroup());
    } catch (err) {
      setError(profileError(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Drawer open onClose={onClose} title={t("Groups")}>
      {state.error ? (
        <ErrorPanel error={state.error} onRetry={() => void state.reload()} />
      ) : !state.data ? (
        <Spinner />
      ) : (
        <form className="space-y-5" onSubmit={save}>
          <div className="flex items-end gap-2">
            <div className="min-w-0 flex-1 space-y-1.5">
              <Label htmlFor="viewer-group-selector">{t("Group")}</Label>
              <Select
                id="viewer-group-selector"
                sheetTitle={t("Group")}
                value={group.id}
                disabled={busy}
                onChange={(event) =>
                  select(allGroups.find((item) => item.id === event.target.value) ?? emptyGroup())
                }
              >
                {!group.id && <option value="">{t("New group")}</option>}
                {allGroups.map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name}
                  </option>
                ))}
              </Select>
            </div>
            <Button variant="outline" disabled={busy} onClick={() => select(emptyGroup())}>
              {t("New group")}
            </Button>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="viewer-group-name">{t("Name")}</Label>
            <Input
              id="viewer-group-name"
              value={group.name}
              maxLength={100}
              required
              disabled={busy}
              onChange={(event) => setDraft({ ...group, name: event.target.value })}
            />
          </div>
          <fieldset className="space-y-2" disabled={busy}>
            <legend className="mb-2 text-sm font-medium">{t("Viewers")}</legend>
            <Input
              type="search"
              aria-label={t("Search viewers")}
              placeholder={t("Search viewers")}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
            <div className="max-h-64 divide-y divide-border overflow-y-auto rounded-lg border border-border">
              {viewers.length === 0 && (
                <p className="p-3 text-sm text-fg-muted">{t("No viewers found")}</p>
              )}
              {viewers.map((viewer) => {
                const checked = group.viewerIds.includes(viewer.id);
                return (
                  <label
                    key={viewer.id}
                    className="flex cursor-pointer items-center gap-3 px-3 py-2.5"
                  >
                    <Checkbox
                      checked={checked}
                      onChange={() =>
                        setDraft({
                          ...group,
                          viewerIds: checked
                            ? group.viewerIds.filter((id) => id !== viewer.id)
                            : [...group.viewerIds, viewer.id],
                        })
                      }
                    />
                    <span className="text-sm">{viewerName(viewer)}</span>
                  </label>
                );
              })}
            </div>
          </fieldset>
          {error && (
            <p role="alert" className="text-sm text-danger">
              {error}
            </p>
          )}
          <div className="flex justify-between gap-2">
            {group.id && (
              <Button variant="outline" disabled={busy} onClick={() => void remove()}>
                {t("Delete group")}
              </Button>
            )}
            <Button className="ml-auto" type="submit" disabled={busy || !group.name.trim()}>
              {t("Save")}
            </Button>
          </div>
        </form>
      )}
    </Drawer>
  );
}

export function profileError(error: unknown) {
  switch (error instanceof ApiError && error.code) {
    case "pin_required_for_group":
      return t("Set a PIN before adding this profile.");
    case "revision_conflict":
      return t("This group changed. Open it again.");
    case "invalid_request":
      return t("Check the information and try again.");
    case "not_found":
      return t("This is no longer available.");
    case "forbidden":
      return t("You do not have access to this setting.");
    case "resource_capacity":
      return t("The server is busy. Try again shortly.");
    default:
      return errorMessage(error);
  }
}
