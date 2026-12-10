import { Button, Input, toast } from "@braedonsaunders/appkit-ui";
import { useState } from "react";
import { SaveBar } from "../../components/SaveBar";
import { Field } from "../../components/fields";
import { getLocale, t } from "../../i18n";
import { api } from "../../lib/api";
import type { CacheSnapshot } from "./Cache";

const GB = 1_000_000_000;

function formatMemorySize(bytes: number): string {
  const useGB = bytes === 0 || bytes >= GB;
  return new Intl.NumberFormat(getLocale(), {
    style: "unit",
    unit: useGB ? "gigabyte" : "megabyte",
    maximumFractionDigits: 2,
  }).format(bytes / (useGB ? GB : 1_000_000));
}

export function MemoryCacheSettings({
  memory,
  savedBytes,
  locked,
  onSaved,
}: {
  memory?: CacheSnapshot["memory"];
  savedBytes: number;
  locked: boolean;
  onSaved: () => Promise<void>;
}) {
  const [size, setSize] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const bytes = Math.round(Number(size) * GB);
  const canSave =
    size !== null &&
    size !== "" &&
    Number.isSafeInteger(bytes) &&
    bytes >= 0 &&
    bytes !== savedBytes;

  async function save() {
    if (!canSave || locked || saving) return;
    setSaving(true);
    setError(null);
    try {
      await api.putSection("cache", { memoryBytes: bytes });
      await onSaved();
      setSize(null);
      toast.success(t("Memory cache saved"));
    } catch (err) {
      setError(err);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="space-y-2 border-t border-border pt-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <p className="text-xs text-fg-muted">{t("Memory cache")}</p>
          <p className="text-sm font-semibold tabular-nums">
            {memory
              ? memory.requestedBytes > 0
                ? t("{used} of {limit} in use", {
                    used: formatMemorySize(memory.usedBytes),
                    limit: formatMemorySize(memory.limitBytes),
                  })
                : t("Off")
              : "—"}
          </p>
        </div>
        {locked ? (
          <span className="text-xs text-fg-muted">{t("Fixed by operator policy")}</span>
        ) : (
          <Button
            size="sm"
            variant="outline"
            disabled={saving}
            aria-expanded={size !== null}
            onClick={() => {
              setError(null);
              setSize(size === null ? String(savedBytes / GB) : null);
            }}
          >
            {t("Set memory size")}
          </Button>
        )}
      </div>
      {memory && memory.limitBytes < memory.requestedBytes && (
        <p className="text-xs text-warning">
          {t("Limited to {limit} based on available memory. You asked for {requested}.", {
            limit: formatMemorySize(memory.limitBytes),
            requested: formatMemorySize(memory.requestedBytes),
          })}
        </p>
      )}
      <SaveBar
        dirty={
          size !== null && (canSave || !Number.isSafeInteger(bytes) || bytes < 0 || size === "")
        }
        saving={saving}
        disabled={locked || !canSave}
        error={error}
        onSave={save}
        onDiscard={() => {
          setSize(null);
          setError(null);
        }}
      />
      {size !== null && !locked ? (
        <Field
          label={t("Memory cache size (GB)")}
          htmlFor="memory-cache-size"
          hint={t(
            "Keeps recent playback data in memory for faster seeks. Set to 0 to turn it off.",
          )}
        >
          <Input
            id="memory-cache-size"
            type="number"
            min={0}
            step="any"
            value={size}
            disabled={locked || saving}
            onChange={(event) => setSize(event.target.value)}
          />
        </Field>
      ) : null}
    </div>
  );
}
