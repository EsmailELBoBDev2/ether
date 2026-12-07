import {
  Button,
  SettingsRow as CompactRow,
  SettingsSection,
  Spinner,
} from "@braedonsaunders/appkit-ui";
import { useState } from "react";
import { SettingsRow } from "../../components/SettingsRow";
import { ToolbarPicker } from "../../components/ToolbarPicker";
import { ErrorPanel } from "../../components/feedback";
import { NumberInput } from "../../components/fields";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { formatBytes, formatNumber } from "../../lib/format";
import { useAsync } from "../../lib/hooks";
import { environmentLockNote } from "../settings/SchemaForm";

const GiB = 1024 ** 3;

export type ArtworkStorage = {
  totalBytes: number;
  keptBytes: number;
  workingBytes: number;
  images: number;
  packs: number;
  budgetBytes: number;
  fixedBytes: number;
  locked: boolean;
};

export function CacheArtwork() {
  const storage = useAsync((signal) => apiFetch<ArtworkStorage>("/cache/artwork", { signal }), []);
  const [draft, setDraft] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const data = storage.data;

  async function change(path: string, init: RequestInit) {
    setBusy(true);
    setError(null);
    try {
      await apiFetch(path, init);
      await storage.reload();
      setDraft(null);
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  if (!data) {
    return storage.error ? (
      <ErrorPanel error={storage.error} onRetry={() => void storage.reload()} />
    ) : (
      <Spinner />
    );
  }

  const budget = draft ?? data.fixedBytes;
  const automatic = budget === 0;
  const counts = [
    [t("Total on disk"), formatBytes(data.totalBytes)],
    [t("Kept artwork"), formatBytes(data.keptBytes)],
    [t("Working artwork"), formatBytes(data.workingBytes)],
    [t("Images"), formatNumber(data.images)],
    [t("Pack files"), formatNumber(data.packs)],
  ];

  return (
    <div className="mx-auto w-full max-w-[1600px] space-y-5 p-4 sm:p-5">
      {error ? <ErrorPanel error={error} /> : null}
      <SettingsSection
        title={t("Storage used")}
        footer={
          <Button
            variant="secondary"
            disabled={busy || data.workingBytes === 0}
            onClick={() => {
              if (window.confirm(t("Clear working artwork? Kept images will stay."))) {
                void change("/cache/artwork/clear-working", { method: "POST" });
              }
            }}
          >
            {t("Clear working artwork")}
          </Button>
        }
      >
        {counts.map(([label, value]) => (
          <CompactRow key={label} title={label} control={<span>{value}</span>} />
        ))}
      </SettingsSection>
      <SettingsSection
        title={t("Budget")}
        footer={
          draft !== null && draft !== data.fixedBytes ? (
            <Button
              disabled={busy}
              onClick={() =>
                void change("/cache/artwork", {
                  method: "PUT",
                  body: JSON.stringify({ fixedBytes: budget }),
                })
              }
            >
              {t("Save budget")}
            </Button>
          ) : undefined
        }
      >
        <SettingsRow
          title={t("Artwork budget")}
          description={data.locked ? environmentLockNote("ETHER_ARTWORK_BUDGET_BYTES") : undefined}
          control={
            <ToolbarPicker
              ariaLabel={t("Artwork budget")}
              value={automatic ? "automatic" : "fixed"}
              searchable={false}
              disabled={data.locked || busy}
              onChange={(mode) =>
                setDraft(mode === "automatic" ? 0 : Math.max(GiB / 4, data.budgetBytes))
              }
              options={[
                { value: "automatic", label: t("Automatic") },
                { value: "fixed", label: t("Fixed size") },
              ]}
            />
          }
        />
        {!automatic && (
          <SettingsRow
            title={<label htmlFor="artwork-fixed-size">{t("Fixed size")}</label>}
            control={
              <span className="flex items-center gap-2">
                <NumberInput
                  id="artwork-fixed-size"
                  className="w-28"
                  min={0.01}
                  step={0.25}
                  disabled={data.locked || busy}
                  value={budget / GiB}
                  onChange={(value) => setDraft(Math.max(1, Math.round(value * GiB)))}
                />
                <span className="text-xs text-fg-muted">GiB</span>
              </span>
            }
          />
        )}
        <CompactRow
          title={t("Current budget")}
          description={
            data.keptBytes > data.budgetBytes ? t("Kept artwork is over the budget.") : undefined
          }
          control={<span>{formatBytes(data.budgetBytes)}</span>}
        />
      </SettingsSection>
    </div>
  );
}
