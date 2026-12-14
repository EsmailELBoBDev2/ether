import { Button, Input, Label, confirmDialog } from "@braedonsaunders/appkit-ui";
import { useId, useState, type FormEvent } from "react";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { profileError } from "./ViewerGroups";

export function ViewerProfilePIN({
  id,
  pinRequired,
  onChange,
}: {
  id: number;
  pinRequired: boolean;
  onChange: (required: boolean) => void;
}) {
  const inputId = useId();
  const [pin, setPIN] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function save(value: string | null) {
    setBusy(true);
    setError("");
    try {
      const result = await apiFetch<{ pinRequired: boolean }>(`/users/${id}/profile-pin`, {
        method: "PUT",
        body: JSON.stringify({ pin: value }),
      });
      onChange(result.pinRequired);
      setPIN("");
    } catch (err) {
      setError(profileError(err));
    } finally {
      setBusy(false);
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    if (/^\d{4,12}$/.test(pin)) void save(pin);
  }

  async function clear() {
    if (
      await confirmDialog({
        message: t("Remove profile PIN?"),
        confirmLabel: t("Remove PIN"),
        tone: "danger",
      })
    ) {
      await save(null);
    }
  }

  return (
    <section className="space-y-3 rounded-xl border border-border bg-surface p-5">
      <h2 className="font-semibold">{t("Profile PIN")}</h2>
      <form className="space-y-2" onSubmit={submit}>
        <Label htmlFor={inputId}>{pinRequired ? t("New PIN") : t("PIN")}</Label>
        <div className="flex flex-wrap gap-2">
          <Input
            id={inputId}
            className="w-40"
            type="password"
            inputMode="numeric"
            autoComplete="new-password"
            minLength={4}
            maxLength={12}
            pattern="[0-9]{4,12}"
            placeholder={t("4 to 12 digits")}
            value={pin}
            disabled={busy}
            onChange={(event) => setPIN(event.target.value)}
          />
          <Button type="submit" disabled={busy || !/^\d{4,12}$/.test(pin)}>
            {t("Save")}
          </Button>
          {pinRequired && (
            <Button variant="outline" disabled={busy} onClick={() => void clear()}>
              {t("Remove PIN")}
            </Button>
          )}
        </div>
        {error && (
          <p role="alert" className="text-sm text-danger">
            {error}
          </p>
        )}
      </form>
    </section>
  );
}
