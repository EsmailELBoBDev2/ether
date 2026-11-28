import { Button, Spinner, toast } from "@braedonsaunders/appkit-ui";
import { useState } from "react";
import { ErrorPanel } from "../../../components/feedback";
import { t } from "../../../i18n";
import { apiFetch } from "../../../lib/api";
import { useAsync } from "../../../lib/hooks";
import { ManualTitleFields, type Fields } from "./ManualTitleFields";

type Details = { fields: Fields; locked: string[]; manualType?: string };
type Edit = { fields?: Partial<Fields>; reset?: string[]; resetAll?: boolean };

export const titleEditsPath = (key: string) => `/catalog/title/${encodeURIComponent(key)}/edits`;
export const editTitleDetails = (key: string, edit: Edit) =>
  apiFetch<Details>(titleEditsPath(key), { method: "PATCH", body: JSON.stringify(edit) });

export function EditTitleDetails({
  titleKey,
  onSaved,
  onClose,
}: {
  titleKey: string;
  onSaved: () => void;
  onClose: () => void;
}) {
  const loaded = useAsync(
    (signal) => apiFetch<Details>(titleEditsPath(titleKey), { signal }),
    [titleKey],
  );
  const [updated, setUpdated] = useState<Details>();
  const [draft, setDraft] = useState<Partial<Fields>>({});
  const [busy, setBusy] = useState(false);
  const details = updated ?? loaded.data;
  if (loaded.error)
    return <ErrorPanel className="m-5" error={loaded.error} onRetry={() => void loaded.reload()} />;
  if (!details)
    return (
      <div className="grid min-h-64 place-items-center">
        <Spinner label={t("Loading title details")} />
      </div>
    );

  async function save(edit: Edit) {
    setBusy(true);
    try {
      setUpdated(await editTitleDetails(titleKey, edit));
      if (edit.reset?.length) {
        setDraft((old) =>
          Object.fromEntries(Object.entries(old).filter(([key]) => !edit.reset?.includes(key))),
        );
      } else {
        setDraft({});
      }
      onSaved();
      toast.success(t("Changes saved"));
    } catch {
      toast.error(t("Could not save changes"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form
      className="grid gap-4 p-5"
      onSubmit={(event) => {
        event.preventDefault();
        void save({ fields: draft });
      }}
    >
      <h2 className="text-base font-semibold">{t("Edit details")}</h2>
      <ManualTitleFields
        fields={{ ...details.fields, ...draft }}
        locked={details.locked}
        disabled={busy}
        showSearch={!!details.manualType}
        onChange={(field, value) => setDraft((old) => ({ ...old, [field]: value }))}
        onReset={(field) => void save({ reset: [field] })}
      />
      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-border pt-4">
        {details.locked.length ? (
          <Button
            type="button"
            variant="ghost"
            className="mr-auto"
            disabled={busy}
            onClick={() => void save({ resetAll: true })}
          >
            {t("Reset all to source")}
          </Button>
        ) : null}
        <Button type="button" variant="outline" disabled={busy} onClick={onClose}>
          {t("Done")}
        </Button>
        <Button type="submit" disabled={busy || !Object.keys(draft).length}>
          {t("Save changes")}
        </Button>
      </div>
    </form>
  );
}
