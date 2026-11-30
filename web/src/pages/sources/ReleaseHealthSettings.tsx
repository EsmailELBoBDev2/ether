import {
  Button,
  Input,
  SettingsRow as SwitchRow,
  Switch,
  Textarea,
  toast,
} from "@braedonsaunders/appkit-ui";
import { useState, type FormEvent } from "react";
import { SettingsRow } from "../../components/SettingsRow";
import { Section } from "../../components/layout";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import type { EtherConfig } from "../../lib/types";
import { toastError } from "./form";

type HealthSettings = NonNullable<EtherConfig["usenet"]["releaseHealth"]>;
type Draft = Pick<HealthSettings, "lookup" | "report" | "playEvents"> & {
  listText: string;
  hubUrl: string;
};

export function ReleaseHealthSettings({
  saved,
  operatorLists,
  operatorHub,
  listsLocked,
  hubLocked,
  onSaved,
}: {
  saved?: HealthSettings;
  operatorLists?: string[] | null;
  operatorHub?: string;
  listsLocked?: boolean;
  hubLocked?: boolean;
  onSaved: () => Promise<void>;
}) {
  const [draft, setDraft] = useState<Partial<Draft>>({});
  const [saving, setSaving] = useState(false);
  const current: Draft = {
    listText: saved?.blocklistUrls?.join("\n") ?? "",
    hubUrl: saved?.hubUrl ?? "",
    lookup: saved?.lookup ?? false,
    report: saved?.report ?? false,
    playEvents: saved?.playEvents ?? false,
    ...draft,
  };
  const dirty = Object.keys(draft).length > 0;
  const set = (patch: Partial<Draft>) => setDraft((previous) => ({ ...previous, ...patch }));
  const environment = t("Managed by an environment variable");

  async function save(event: FormEvent) {
    event.preventDefault();
    setSaving(true);
    try {
      await api.putSection("usenet", {
        releaseHealth: {
          blocklistUrls: listsLocked
            ? undefined
            : current.listText
                .split("\n")
                .map((line) => line.trim())
                .filter(Boolean),
          hubUrl: hubLocked ? undefined : current.hubUrl.trim(),
          lookup: current.lookup,
          report: current.report,
          playEvents: current.playEvents,
        },
      });
      await onSaved();
      setDraft({});
      toast.success(t("Changes saved"));
    } catch (error) {
      toastError(t("Could not save release health settings"), error);
    } finally {
      setSaving(false);
    }
  }

  return (
    <Section id="release-health" title={t("Usenet release health")} bodyClassName="px-1 sm:px-4">
      <form onSubmit={(event) => void save(event)} className="space-y-1">
        <fieldset disabled={saving}>
          {operatorLists && operatorLists.length > 0 && (
            <SettingsRow
              className="max-sm:gap-2 max-sm:py-2"
              title={t("Operator blocklist URLs")}
              description={environment}
              control={
                <Textarea
                  aria-label={t("Operator blocklist URLs")}
                  className="sm:w-72"
                  rows={2}
                  readOnly
                  value={operatorLists.join("\n")}
                />
              }
            />
          )}
          <SettingsRow
            className="max-sm:gap-2 max-sm:py-2"
            title={t("Release blocklist URLs")}
            description={t(
              "Add one trusted URL per line. Ether refreshes the lists in the background.",
            )}
            control={
              <Textarea
                aria-label={t("Release blocklist URLs")}
                className="sm:w-72"
                rows={2}
                spellCheck={false}
                readOnly={listsLocked}
                value={listsLocked ? (saved?.blocklistUrls?.join("\n") ?? "") : current.listText}
                placeholder={
                  listsLocked ? t("Managed by operator policy") : "https://example.net/list"
                }
                onChange={(event) => set({ listText: event.currentTarget.value })}
              />
            }
          />
          <SettingsRow
            className="max-sm:gap-2 max-sm:py-2"
            title={t("Release health hub URL")}
            description={t(
              "With either hub switch on, the hub can see release digests and your enabled provider hostnames. Reports also include the outcome and time. Ether sends no titles, credentials, indexer URLs or message IDs to the hub.",
            )}
            control={
              <Input
                aria-label={t("Release health hub URL")}
                className="sm:w-72"
                type="url"
                spellCheck={false}
                readOnly={hubLocked}
                value={hubLocked ? (operatorHub ?? "") : current.hubUrl}
                placeholder={hubLocked ? environment : "https://example.net"}
                onChange={(event) => set({ hubUrl: event.currentTarget.value })}
              />
            }
          />
          <HealthSwitch
            label={t("Look up releases before playback")}
            value={Boolean(current.lookup)}
            onChange={(lookup) => set({ lookup })}
          />
          <HealthSwitch
            label={t("Report confirmed outcomes to the hub")}
            value={Boolean(current.report)}
            onChange={(report) => set({ report })}
          />
          <HealthSwitch
            label={t("Publish release play outcomes to Flows")}
            help={t("These events include Usenet message IDs. A Flow can store or forward them.")}
            value={Boolean(current.playEvents)}
            onChange={(playEvents) => set({ playEvents })}
          />
        </fieldset>
        <div className="flex justify-end px-4 pb-4 pt-2">
          <Button type="submit" disabled={!dirty || saving}>
            {t("Save changes")}
          </Button>
        </div>
      </form>
    </Section>
  );
}

function HealthSwitch({
  label,
  value,
  onChange,
  help,
}: {
  label: string;
  value: boolean;
  onChange: (value: boolean) => void;
  help?: string;
}) {
  return (
    <SwitchRow
      className="max-sm:gap-2 max-sm:py-2"
      title={label}
      description={help}
      control={
        <Switch
          aria-label={label}
          checked={value}
          onChange={(event) => onChange(event.currentTarget.checked)}
        />
      }
    />
  );
}
