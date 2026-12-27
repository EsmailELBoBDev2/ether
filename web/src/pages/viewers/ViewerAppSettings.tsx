import { Select, SettingsSection, Switch, toast } from "@braedonsaunders/appkit-ui";
import { useEffect, useState } from "react";
import { ErrorPanel, LoadingRows } from "../../components/feedback";
import { SettingsRow } from "../../components/SettingsRow";
import { t } from "../../i18n";
import { apiFetch, errorMessage } from "../../lib/api";
import { useAsync } from "../../lib/hooks";

type SkipMode = "button" | "automatic" | "off";

/** One viewer's app settings, as GET /api/viewers/{id}/app-settings answers. */
type AppSettings = {
  autoplayNext: boolean;
  stillWatching: number;
  skipIntro: SkipMode;
  skipCredits: SkipMode;
  skipRecap: SkipMode;
  hideSpoilers: { stills: boolean; summaries: boolean; names: boolean };
};

type Reply = { settings: AppSettings; stored: boolean };

/** A change to any subset of the fields; hideSpoilers may be partial too. */
type Change = Partial<Omit<AppSettings, "hideSpoilers">> & {
  hideSpoilers?: Partial<AppSettings["hideSpoilers"]>;
};

type Option = { value: string; label: string };

function Choice({
  label,
  value,
  options,
  disabled,
  onPick,
}: {
  label: string;
  value: string;
  options: Option[];
  disabled: boolean;
  onPick: (value: string) => void;
}) {
  return (
    <Select
      aria-label={label}
      value={value}
      disabled={disabled}
      onChange={(e) => onPick(e.target.value)}
    >
      {options.map((option) => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))}
    </Select>
  );
}

/**
 * The viewer's app settings: what Vela shows under Settings, kept on the
 * server so it follows them to every device. Jellyfin and Emby read the
 * ones they support. Each change saves at once, like the viewer's own
 * Settings screen.
 */
export function ViewerAppSettings({ id }: { id: number }) {
  const saved = useAsync(
    (signal) => apiFetch<Reply>(`/viewers/${id}/app-settings`, { signal }),
    [id],
  );
  const [reply, setReply] = useState<Reply | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (saved.data) setReply(saved.data);
  }, [saved.data]);
  if (saved.error) return <ErrorPanel error={saved.error} onRetry={() => void saved.reload()} />;
  if (!reply) return <LoadingRows rows={3} />;
  const s = reply.settings;

  const save = async (change: Change) => {
    setBusy(true);
    try {
      const next = await apiFetch<Reply>(`/viewers/${id}/app-settings`, {
        method: "PUT",
        body: JSON.stringify(change),
      });
      setReply(next);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  const skipOptions: Option[] = [
    { value: "button", label: t("Show a button") },
    { value: "automatic", label: t("Skip automatically") },
    { value: "off", label: t("Off") },
  ];
  const skipRow = (key: "skipIntro" | "skipCredits" | "skipRecap", title: string) => (
    <SettingsRow
      title={title}
      control={
        <Choice
          label={title}
          value={s[key]}
          options={skipOptions}
          disabled={busy}
          onPick={(value) => {
            const change: Change = {};
            change[key] = value as SkipMode;
            void save(change);
          }}
        />
      }
    />
  );
  const spoilerRow = (key: "stills" | "summaries" | "names", title: string) => (
    <SettingsRow
      className="max-sm:flex-row max-sm:items-center"
      title={title}
      control={
        <Switch
          aria-label={title}
          checked={s.hideSpoilers[key]}
          disabled={busy}
          onChange={(e) => {
            const hideSpoilers: Change["hideSpoilers"] = {};
            hideSpoilers[key] = e.target.checked;
            void save({ hideSpoilers });
          }}
        />
      }
    />
  );

  return (
    <SettingsSection
      title={t("App settings")}
      description={t("Used by Vela, and by Jellyfin and Emby where they support it.")}
    >
      {!reply.stored ? (
        <p className="text-sm text-fg-muted">
          {t(
            "Vela sends this viewer's own choices the first time they open it, unless you change one here first.",
          )}
        </p>
      ) : null}
      <SettingsRow
        className="max-sm:flex-row max-sm:items-center"
        title={t("Play the next episode automatically")}
        control={
          <Switch
            aria-label={t("Play the next episode automatically")}
            checked={s.autoplayNext}
            disabled={busy}
            onChange={(e) => void save({ autoplayNext: e.target.checked })}
          />
        }
      />
      <SettingsRow
        title={t("Ask if they're still watching")}
        control={
          <Choice
            label={t("Ask if they're still watching")}
            value={String(s.stillWatching)}
            options={[
              { value: "3", label: t("After 3 episodes") },
              { value: "5", label: t("After 5 episodes") },
              { value: "0", label: t("Never") },
            ]}
            disabled={busy}
            onPick={(value) => void save({ stillWatching: Number(value) })}
          />
        }
      />
      {skipRow("skipIntro", t("Skip intro"))}
      {skipRow("skipCredits", t("Skip credits"))}
      {skipRow("skipRecap", t("Skip recap"))}
      {spoilerRow("stills", t("Hide episode stills"))}
      {spoilerRow("summaries", t("Hide episode summaries"))}
      {spoilerRow("names", t("Hide episode names"))}
    </SettingsSection>
  );
}
