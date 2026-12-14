import {
  Alert,
  AlertDescription,
  Button,
  Input,
  SettingsSection,
  Spinner,
  confirmDialog,
  toast,
} from "@braedonsaunders/appkit-ui";
import { KeyRound, Plus } from "lucide-react";
import { useId, useState } from "react";
import { CopyButton } from "../../components/CopyButton";
import { Drawer } from "../../components/Drawer";
import { SettingsRow } from "../../components/SettingsRow";
import { t } from "../../i18n";
import { ApiError, apiFetch } from "../../lib/api";
import { formatDateTime } from "../../lib/format";
import { useAsync } from "../../lib/hooks";

export type OwnerAPIToken = {
  id: string;
  name: string;
  scope: "read" | "full";
  expiresAt: number;
  lastUsed: number;
  createdAt: number;
};

const endpoint = "/owner-api-tokens";

export function OwnerAPITokens() {
  const list = useAsync(
    (signal) => apiFetch<{ tokens: OwnerAPIToken[] }>(endpoint, { signal }),
    [],
  );
  const [createOpen, setCreateOpen] = useState(false);
  const [revoking, setRevoking] = useState(false);

  async function revoke(token: OwnerAPIToken) {
    setRevoking(true);
    try {
      if (
        !(await confirmDialog({
          title: t("Revoke this API token?"),
          message: t("Tools using {name} will lose access right away.", { name: token.name }),
          confirmLabel: t("Revoke"),
          tone: "danger",
        }))
      )
        return;
      await apiFetch(`${endpoint}/${encodeURIComponent(token.id)}`, { method: "DELETE" });
      toast.success(t("API token revoked"));
      await list.reload();
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) {
        await list.reload();
      } else {
        toast.error(t("Could not revoke the API token."));
      }
    } finally {
      setRevoking(false);
    }
  }

  return (
    <>
      <Alert variant="info">
        <KeyRound size={16} aria-hidden />
        <AlertDescription>
          {t(
            "API tokens let scripts and other apps connect to Ether. Give each app its own token so you can take away its access any time.",
          )}
        </AlertDescription>
      </Alert>
      <SettingsSection>
        <SettingsRow
          title={<h2 className="font-semibold">{t("API tokens")}</h2>}
          className="max-sm:flex-row max-sm:items-center"
          control={
            <Button type="button" size="sm" onClick={() => setCreateOpen(true)}>
              <Plus size={14} aria-hidden />
              {t("Create token")}
            </Button>
          }
        />
        {list.error ? (
          <div className="flex flex-wrap items-center justify-between gap-2 px-5 py-4">
            <p className="text-sm text-fg-muted" role="alert">
              {t("Could not load API tokens.")}
            </p>
            <Button variant="outline" size="sm" onClick={() => void list.reload()}>
              {t("Try again")}
            </Button>
          </div>
        ) : null}
        {!list.data && list.loading ? (
          <div className="px-5 py-4">
            <Spinner size={18} label={t("Loading API tokens")} />
          </div>
        ) : list.data?.tokens.length === 0 ? (
          <p className="px-5 py-4 text-sm text-fg-muted">{t("No API tokens yet.")}</p>
        ) : (
          list.data?.tokens.map((token) => (
            <SettingsRow
              key={token.id}
              title={token.name}
              description={
                <span className="flex flex-wrap gap-x-2 gap-y-0.5">
                  <span>{token.scope === "read" ? t("Read only") : t("Full access")}</span>
                  <span aria-hidden>·</span>
                  <span>
                    {t("Expires {time}", {
                      time: token.expiresAt
                        ? formatDateTime(new Date(token.expiresAt))
                        : t("Never"),
                    })}
                  </span>
                  <span aria-hidden>·</span>
                  <span>
                    {t("Last used {time}", {
                      time: token.lastUsed ? formatDateTime(new Date(token.lastUsed)) : t("Never"),
                    })}
                  </span>
                </span>
              }
              control={
                <Button
                  variant="outline"
                  size="sm"
                  disabled={revoking}
                  onClick={() => void revoke(token)}
                >
                  {t("Revoke")}
                </Button>
              }
            />
          ))
        )}
      </SettingsSection>
      {createOpen ? (
        <CreateTokenDrawer
          onClose={() => setCreateOpen(false)}
          onCreated={() => void list.reload()}
        />
      ) : null}
    </>
  );
}

function dateInputValue(daysFromToday: number) {
  const date = new Date();
  date.setDate(date.getDate() + daysFromToday);
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${date.getFullYear()}-${month}-${day}`;
}

function createError(error: unknown) {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "owner_api_expiry":
        return t("Choose an expiry date in the future.");
      case "owner_api_name":
        return t("Enter a name with 1 to 64 characters.");
      case "owner_api_not_ready":
        return t("Every server in the cluster must support API tokens before you can create one.");
    }
  }
  return t("Could not create an API token.");
}

function CreateTokenDrawer({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const formId = useId();
  const [name, setName] = useState("");
  const [scope, setScope] = useState<OwnerAPIToken["scope"]>("read");
  const [expiry, setExpiry] = useState(() => dateInputValue(30));
  const [secret, setSecret] = useState<string>();
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<unknown>();

  async function create() {
    if (creating) return;
    setCreating(true);
    setError(undefined);
    try {
      const expiresAt = new Date(`${expiry}T23:59:59`).getTime();
      const result = await apiFetch<{ token: string }>(endpoint, {
        method: "POST",
        body: JSON.stringify({ name: name.trim(), scope, expiresAt }),
      });
      setSecret(result.token);
      onCreated();
    } catch (err) {
      setError(err);
    } finally {
      setCreating(false);
    }
  }

  return (
    <Drawer
      open
      title={secret ? t("API token created") : t("Create API token")}
      size="md"
      onClose={() => {
        if (!creating) onClose();
      }}
      footer={
        <div className="flex w-full justify-end gap-2">
          {secret ? (
            <>
              <CopyButton value={secret} label={t("Copy token")} />
              <Button onClick={onClose}>{t("Done")}</Button>
            </>
          ) : (
            <>
              <Button variant="outline" disabled={creating} onClick={onClose}>
                {t("Cancel")}
              </Button>
              <Button type="submit" form={formId} disabled={creating || !name.trim() || !expiry}>
                {creating ? t("Creating…") : t("Create token")}
              </Button>
            </>
          )}
        </div>
      }
    >
      {secret ? (
        <div className="space-y-4">
          <Alert variant="warning">
            <AlertDescription>
              {t("Copy this token now and keep it somewhere safe. Ether shows it only once.")}
            </AlertDescription>
          </Alert>
          <code className="block break-all rounded-lg border border-border bg-bg-subtle px-3 py-2 font-mono text-sm text-fg select-all">
            {secret}
          </code>
        </div>
      ) : (
        <form
          id={formId}
          className="space-y-5"
          onSubmit={(event) => {
            event.preventDefault();
            void create();
          }}
        >
          <label className="block space-y-2 text-sm font-medium">
            <span>{t("Name")}</span>
            <Input
              required
              maxLength={64}
              value={name}
              onChange={(event) => setName(event.currentTarget.value)}
            />
          </label>
          <fieldset className="space-y-3">
            <legend className="mb-2 text-sm font-medium">{t("Access level")}</legend>
            <label className="flex items-start gap-2 text-sm">
              <input
                className="mt-1"
                type="radio"
                name="scope"
                checked={scope === "read"}
                onChange={() => setScope("read")}
              />
              <span>
                <span className="block font-medium">{t("Read only")}</span>
                <span className="block text-fg-muted">{t("Check status and scan progress.")}</span>
              </span>
            </label>
            <label className="flex items-start gap-2 text-sm">
              <input
                className="mt-1"
                type="radio"
                name="scope"
                checked={scope === "full"}
                onChange={() => setScope("full")}
              />
              <span>
                <span className="block font-medium">{t("Full access")}</span>
                <span className="block text-fg-muted">
                  {t(
                    "Make changes in Ether, including starting scans. Sign-in and token settings stay in the console.",
                  )}
                </span>
              </span>
            </label>
          </fieldset>
          <label className="block space-y-2 text-sm font-medium">
            <span>{t("Expiry date")}</span>
            <Input
              required
              type="date"
              min={dateInputValue(0)}
              value={expiry}
              onChange={(event) => setExpiry(event.currentTarget.value)}
            />
          </label>
          {error ? (
            <Alert variant="destructive" role="alert">
              <AlertDescription>{createError(error)}</AlertDescription>
            </Alert>
          ) : null}
        </form>
      )}
    </Drawer>
  );
}
